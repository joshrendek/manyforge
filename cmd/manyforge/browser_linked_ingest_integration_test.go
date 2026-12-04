//go:build integration

package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/authz"
	"github.com/manyforge/manyforge/internal/platform/auth"
	mfcrypto "github.com/manyforge/manyforge/internal/platform/crypto"
	"github.com/manyforge/manyforge/internal/platform/db/testdb"
	"github.com/manyforge/manyforge/internal/platform/httpx"
	"github.com/manyforge/manyforge/internal/platform/observability"
	"github.com/manyforge/manyforge/internal/telemetry"
	"github.com/manyforge/manyforge/internal/tenancy"
)

func TestBrowserLinkedIngestThroughProductionRouter(t *testing.T) {
	ctx := context.Background()
	tdb, err := testdb.Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tdb.Close(ctx) })
	account, principal := uuid.New(), uuid.New()
	if _, err := tdb.Super.Exec(ctx, `INSERT INTO account(id,email,display_name,status,email_verified_at)
		VALUES($1,'linked-owner@example.test','Linked owner','active',now())`, account); err != nil {
		t.Fatal(err)
	}
	if _, err := tdb.Super.Exec(ctx, `INSERT INTO principal(id,kind,account_id) VALUES($1,'human',$2)`, principal, account); err != nil {
		t.Fatal(err)
	}
	business, err := (&tenancy.Service{DB: tdb.App}).CreateMasterBusiness(ctx, principal, "Forwarding fixture")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tdb.Super.Exec(ctx, "SELECT create_due_partitions()"); err != nil {
		t.Fatal(err)
	}

	sealer, err := mfcrypto.NewSealer(bytes.Repeat([]byte{0x42}, 32))
	if err != nil {
		t.Fatal(err)
	}
	svc := telemetry.NewService(tdb.App, sealer)
	createSite := func(name string) telemetry.Client {
		t.Helper()
		site, err := svc.CreateClient(ctx, principal, business.ID, telemetry.KindAnalytics, name, false, []string{"https://sysward.example"})
		if err != nil {
			t.Fatal(err)
		}
		return site
	}
	live := createSite("sysward.example")
	duplicate := createSite("sysward")

	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	ring, err := auth.NewKeyRing("manyforge", "manyforge-api", "fixture", priv, map[string]ed25519.PublicKey{"fixture": pub})
	if err != nil {
		t.Fatal(err)
	}
	token, err := ring.Sign(principal, time.Minute, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	h := testHandlers()
	h.telemetry = telemetry.NewHandler(svc)
	h.telemetryWrite = httpx.RequirePermission(tdb.App, func(ctx context.Context, tx pgx.Tx, pid, bid uuid.UUID) (httpx.Permissions, error) {
		return authz.Resolve(ctx, tx, pid, bid)
	}, authz.PermTelemetryWrite, func(r *http.Request) (uuid.UUID, error) {
		return uuid.Parse(chi.URLParam(r, "id"))
	})
	h.telemetryPublic = &telemetry.PublicHandler{
		DB: tdb.App, Sealer: sealer, Metrics: observability.NewMetrics(),
		Logger: slog.New(slog.NewJSONHandler(&logs, nil)),
	}
	mux := httpx.NewRouter(ring)
	mountAPIRoutes(mux, h)

	enable := func(site uuid.UUID) string {
		t.Helper()
		path := fmt.Sprintf("/api/v1/businesses/%s/analytics/sites/%s/signing-secret", business.ID, site)
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		var result struct {
			Enabled bool   `json:"enabled"`
			Secret  string `json:"secret"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &result); err != nil || res.Code != http.StatusOK || !result.Enabled || result.Secret == "" {
			t.Fatalf("could not enable forwarding, status %d", res.Code)
		}
		return result.Secret
	}

	const event, ip, ua = "forwarding_selftest", "192.0.2.1", "Mozilla/5.0 (forwarding fixture)"
	path := "/api/v1/telemetry/ingest/" + live.PublishableKey
	send := func(target, signedTarget, secret, reason string) {
		t.Helper()
		now := time.Now().UTC()
		body := fmt.Appendf(nil, `{"analytics":[{"name":%q,"occurred_at":%q,"browser_context":{"ip":%q,"user_agent":%q}}]}`,
			event, now.Format(time.RFC3339), ip, ua)
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = fmt.Fprintf(mac, "%d.POST.%s.", now.Unix(), signedTarget)
		_, _ = mac.Write(body)
		signature := fmt.Sprintf("t=%d,v1=%s", now.Unix(), hex.EncodeToString(mac.Sum(nil)))
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Telemetry-Signature", signature)
		res := httptest.NewRecorder()
		logs.Reset()
		mux.ServeHTTP(res, req)

		if reason == "" {
			if res.Code != http.StatusAccepted || res.Body.String() != "{\"accepted\":1,\"dropped\":0}\n" {
				t.Fatalf("documented signed ingest: status %d, response %s", res.Code, res.Body.String())
			}
			return
		}
		if res.Code != http.StatusUnauthorized || res.Body.String() != "{\"error\":\"unauthorized\"}\n" {
			t.Fatalf("%s: expected a uniform 401, got %d", reason, res.Code)
		}
		var logged map[string]any
		if err := json.Unmarshal(logs.Bytes(), &logged); err != nil {
			t.Fatalf("%s: missing categorical rejection log", reason)
		}
		if logged["reason"] != reason || logged["client_id"] != live.ID.String() || logged["request_id"] != res.Header().Get("X-Request-Id") {
			t.Fatalf("%s: incorrect reason or correlation fields", reason)
		}
		for _, value := range []string{live.PublishableKey, secret, signature, string(body), ip, ua} {
			if strings.Contains(logs.String(), value) {
				t.Fatalf("%s: rejection log contains request data", reason)
			}
		}
	}

	otherSecret := enable(duplicate.ID)
	send(path, path, otherSecret, "signer_not_found")
	secret := enable(live.ID)
	send(path, path, secret, "")
	const testQuery = "?mode=forward%20test"
	send(path+testQuery, path+testQuery, secret, "")
	send(path+testQuery, path, secret, "signature_mismatch")
	send(path, path, otherSecret, "signature_mismatch")

	h.telemetryPublic.Sealer = nil
	send(path, path, secret, "sealer_unavailable")
	h.telemetryPublic.Sealer, err = mfcrypto.NewSealer(bytes.Repeat([]byte{0x43}, 32))
	if err != nil {
		t.Fatal(err)
	}
	send(path, path, secret, "secret_open_failed")
	h.telemetryPublic.Sealer = sealer

	if _, err := tdb.Super.Exec(ctx, "REVOKE EXECUTE ON FUNCTION telemetry_resolve_browser_signer(text) FROM manyforge_app"); err != nil {
		t.Fatal(err)
	}
	send(path, path, secret, "signer_query_error")
	if _, err := tdb.Super.Exec(ctx, "GRANT EXECUTE ON FUNCTION telemetry_resolve_browser_signer(text) TO manyforge_app"); err != nil {
		t.Fatal(err)
	}

	// Simulate a stale generation read. Keep the real writer and its version check.
	if _, err := tdb.Super.Exec(ctx, `CREATE OR REPLACE FUNCTION telemetry_resolve_browser_signer(p_key text)
		RETURNS TABLE(sealed_secret text, version uuid)
		LANGUAGE sql SECURITY DEFINER SET search_path=public AS $$
			SELECT c.browser_signing_secret, gen_random_uuid()
			FROM telemetry_client c WHERE c.publishable_key=p_key
		$$`); err != nil {
		t.Fatal(err)
	}
	send(path, path, secret, "signer_changed")
	var stored int
	if err := tdb.Super.QueryRow(ctx, "SELECT count(*) FROM analytics_event WHERE client_id=$1 AND name=$2 AND acquisition_source='linked'",
		live.ID, event).Scan(&stored); err != nil || stored != 2 {
		t.Fatalf("expected two stored linked events, got %d (%v)", stored, err)
	}
}
