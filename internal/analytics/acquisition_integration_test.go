//go:build integration

package analytics_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/analytics"
	"github.com/manyforge/manyforge/internal/platform/crypto"
	"github.com/manyforge/manyforge/internal/platform/httpx"
	"github.com/manyforge/manyforge/internal/telemetry"
	"github.com/manyforge/manyforge/migrations"
)

func (e *env) acquisition(t *testing.T, site uuid.UUID, event string) (int, analytics.AcquisitionReport) {
	t.Helper()
	resp, err := http.Get(e.srv.URL + "/businesses/" + e.biz.String() + "/analytics/sites/" + site.String() +
		"/acquisition?days=7&event_name=" + event)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var report analytics.AcquisitionReport
	if resp.StatusCode == http.StatusOK {
		if err := json.NewDecoder(resp.Body).Decode(&report); err != nil {
			t.Fatal(err)
		}
	}
	return resp.StatusCode, report
}

func (e *env) collectAcquisitionBucket(t *testing.T, ctx context.Context, day time.Time) {
	t.Helper()
	if _, err := e.tdb.Super.Exec(ctx, `UPDATE rollup_state
		SET watermark_ingested_at = $1 WHERE rollup_name = 'analytics_acquisition_coverage'`, day); err != nil {
		t.Fatal(err)
	}
}

func TestAcquisitionSignedEventMatchesCollectorAndReportsByEntry(t *testing.T) {
	ctx, e := newEnv(t)
	e.collectAcquisitionBucket(t, ctx, timeNow())
	if got := e.collectFull(t, "/entry", "Gemini.Google.com", "", humanUA, "192.0.2.64"); got != 204 {
		t.Fatalf("collect status = %d", got)
	}
	e.collectFull(t, "/pricing", "google.com", "utm_medium=cpc", humanUA, "192.0.2.64")
	e.collectFull(t, "/entry", "google.co.in", "", humanUA, "2001:db8::42")
	e.collectFull(t, "/docs", "", "", humanUA, "192.0.2.44")
	e.collectFull(t, "/bot", "google.com", "", "testbot", "192.0.2.66")

	srv, signing, logs := linkedAnalyticsServer(t, e)
	issued, raw := signingRequest(t, srv.URL, http.MethodPost, e.biz, e.site)
	if issued != 200 {
		t.Fatalf("enable signing: %d %s", issued, raw)
	}
	var config struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal([]byte(raw), &config); err != nil || !strings.HasPrefix(config.Secret, "mfs_") {
		t.Fatalf("no issued key: %v", err)
	}
	target := "/api/v1/telemetry/ingest/" + e.key
	send := func(name, ip, ua string, at time.Time) (int, string) {
		return postBrowserLinked(t, srv.URL, target, config.Secret, linkedEventBody(t, name, ip, ua, at), time.Now())
	}
	var at time.Time
	if err := e.tdb.Super.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&at); err != nil {
		t.Fatal(err)
	}
	for _, ip := range []string{"::ffff:192.0.2.64", "192.0.2.64", "2001:0db8:0:0:0:0:0:42", "192.0.2.99"} {
		if code, body := send("signup_created", ip, humanUA, at); code != 202 || body != "{\"accepted\":1,\"dropped\":0}\n" {
			t.Fatalf("linked event: %d %s (logs %s)", code, body, logs.String())
		}
	}
	if code, body := send("signup_created", "192.0.2.44", humanUA, time.Now().Add(-24*time.Hour)); code != 202 || !strings.Contains(body, `"dropped":1`) {
		t.Fatalf("previous day: %d %s", code, body)
	}
	// Simulate a channel persisted under an earlier version of the rules.
	if _, err := e.tdb.Super.Exec(ctx, `UPDATE analytics_event SET acquisition_channel = 'paid'
		WHERE acquisition_source = 'browser' AND path = '/entry' AND referrer_host = 'gemini.google.com'`); err != nil {
		t.Fatal(err)
	}

	var browserHash, signedHash []byte
	var row, signedRow string
	if err := e.tdb.Super.QueryRow(ctx, `SELECT visitor_hash, to_jsonb(e)::text FROM analytics_event e
		WHERE client_id = $1 AND path = '/entry' AND referrer_host = 'gemini.google.com'`, e.site).
		Scan(&browserHash, &row); err != nil {
		t.Fatal(err)
	}
	if err := e.tdb.Super.QueryRow(ctx, `SELECT visitor_hash, to_jsonb(e)::text FROM analytics_event e
		WHERE client_id = $1 AND acquisition_source = 'linked' AND visitor_hash = $2 LIMIT 1`, e.site, browserHash).
		Scan(&signedHash, &signedRow); err != nil || !bytes.Equal(browserHash, signedHash) || len(signedHash) != 16 {
		t.Fatalf("signed and browser digest mismatch: %v; log %s", err, logs.String())
	}
	for _, forbidden := range []string{humanUA, "192.0.2.64", "::ffff:192.0.2.64", "2001:db8::42"} {
		if strings.Contains(row+signedRow+logs.String(), forbidden) {
			t.Fatalf("identifying input was retained")
		}
	}

	e.rollup(t, ctx)
	ok, report := e.acquisition(t, e.site, "signup_created")
	if ok != 200 || report.Timezone != "UTC" || report.DataAsOf == nil || len(report.Series) != 1 {
		t.Fatalf("acquisition status %d: %+v", ok, report)
	}
	if report.Visits != 3 || report.MatchedVisits != 2 || report.MatchedEvents != 3 || report.UnmatchedEvents != 1 {
		t.Fatalf("bad totals: %+v", report)
	}
	if len(report.LandingPages) != 2 || report.LandingPages[0].Path != "/entry" ||
		report.LandingPages[0].Visits != 2 || report.LandingPages[0].MatchedVisits != 2 ||
		len(report.LandingPages[0].Referrers) != 2 {
		t.Fatalf("bad landings: %+v", report.LandingPages)
	}
	if !slices.EqualFunc(report.Channels, []string{"direct", "organic_search", "paid"},
		func(row analytics.AcquisitionChannel, channel string) bool {
			return row.Channel == channel && row.Visits == 1 && row.Visitors == 1
		}) {
		t.Fatalf("bad channels: %+v", report.Channels)
	}
	e.rollup(t, ctx)
	_, retry := e.acquisition(t, e.site, "signup_created")
	if retry.Visits != report.Visits || retry.MatchedVisits != report.MatchedVisits || retry.MatchedEvents != report.MatchedEvents {
		t.Fatalf("recomputation changed counts: %+v", retry)
	}

	// A status read cannot retrieve the secret.
	if status, raw := signingRequest(t, srv.URL, http.MethodGet, e.biz, e.site); status != 200 || strings.Contains(raw, config.Secret) {
		t.Fatalf("signing status: %d %s", status, raw)
	}
	if status, _ := signingRequest(t, srv.URL, http.MethodPost, e.biz, e.site); status != 200 {
		t.Fatalf("rotation: %d", status)
	}
	if code, _ := send("signup_created", "192.0.2.44", humanUA, time.Now()); code != 401 {
		t.Fatalf("rotated secret status %d", code)
	}
	if _, err := signing.SetBrowserSigning(ctx, e.prin, e.biz, e.site, false); err != nil {
		t.Fatal(err)
	}
}

func linkedAnalyticsServer(t *testing.T, e *env) (*httptest.Server, *telemetry.Service, *bytes.Buffer) {
	t.Helper()
	sealer, err := crypto.NewSealer(make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	logs := &bytes.Buffer{}
	pub := &telemetry.PublicHandler{DB: e.tdb.App, Sealer: sealer, Metrics: e.metrics,
		Logger: slog.New(slog.NewTextHandler(logs, nil))}
	service := telemetry.NewService(e.tdb.App, sealer)
	handler := telemetry.NewHandler(service)
	r := chi.NewRouter()
	r.Route("/api/v1", func(api chi.Router) {
		pub.PublicRoutes(api, func(next http.Handler) http.Handler { return next })
		api.Group(func(group chi.Router) {
			group.Use(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					next.ServeHTTP(w, req.WithContext(httpx.WithPrincipal(req.Context(), e.prin)))
				})
			})
			handler.ReadRoutes(group)
			handler.WriteRoutes(group)
		})
	})
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv, service, logs
}

func signingRequest(t *testing.T, endpoint, method string, business, site uuid.UUID) (int, string) {
	t.Helper()
	url := endpoint + "/api/v1/businesses/" + business.String() + "/analytics/sites/" + site.String() + "/signing-secret"
	req, err := http.NewRequest(method, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	return sendAnalyticsRequest(t, req)
}

func linkedEventBody(t *testing.T, name, ip, ua string, at time.Time) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{"analytics": []map[string]any{{
		"name": name, "occurred_at": at,
		"browser_context": map[string]string{"ip": ip, "user_agent": ua},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func postBrowserLinked(t *testing.T, endpoint, target, secret string, body []byte, signedAt time.Time) (int, string) {
	t.Helper()
	return sendAnalyticsRequest(t, browserLinkedRequest(t, endpoint, target, secret, body, signedAt))
}

func browserLinkedRequest(t *testing.T, endpoint, target, secret string, body []byte, signedAt time.Time) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, endpoint+target, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if secret != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		fmt.Fprintf(mac, "%d.POST.%s.", signedAt.Unix(), target)
		mac.Write(body)
		req.Header.Set("X-Telemetry-Signature", fmt.Sprintf("t=%d,v1=%s", signedAt.Unix(), hex.EncodeToString(mac.Sum(nil))))
	}
	return req
}

func sendAnalyticsRequest(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

func TestAcquisitionUTCBoundaryAndSaltRotation(t *testing.T) {
	ctx, e := newEnv(t)
	today := timeNow()
	yesterday := today.AddDate(0, 0, -1)
	e.collectAcquisitionBucket(t, ctx, yesterday)
	if _, err := e.tdb.Super.Exec(ctx, fmt.Sprintf(
		"CREATE TABLE analytics_event_fixture_previous PARTITION OF analytics_event FOR VALUES FROM ('%s') TO ('%s')",
		yesterday.Format(time.RFC3339), today.Format(time.RFC3339))); err != nil {
		t.Fatal(err)
	}
	if _, err := e.tdb.Super.Exec(ctx, `UPDATE rollup_state
		SET watermark_ingested_at=$1 WHERE rollup_name='analytics_acquisition'`, today.Add(-5*time.Minute)); err != nil {
		t.Fatal(err)
	}

	type visitFixture struct {
		at, hashDay time.Time
		path, name  string
		source      string
	}
	for _, v := range []visitFixture{
		{today.Add(-2 * time.Second), yesterday, "/yesterday-entry", "pageview", "browser"},
		{today.Add(-time.Second), yesterday, "/yesterday-last", "pageview", "browser"},
		{today, today, "/today-entry", "pageview", "browser"},
		{today.Add(time.Second), today, "/today-later", "pageview", "browser"},
		{today.Add(2 * time.Second), yesterday, "", "signup_created", "linked"},
		{today.Add(3 * time.Second), today, "", "signup_created", "linked"},
	} {
		if _, err := e.tdb.Super.Exec(ctx, `INSERT INTO analytics_event
			(tenant_root_id, business_id, client_id, ingested_at, occurred_at, name, path, visitor_hash,
			 acquisition_source, acquisition_channel)
			VALUES ($1,$1,$2,$3,$3,$4,nullif($5,''),analytics_browser_visitor_hash($6,$2,$7,$8),$9,
			        CASE WHEN $9='browser' THEN 'direct' END)`,
			e.biz, e.site, v.at, v.name, v.path, v.hashDay, "192.0.2.22", humanUA, v.source); err != nil {
			t.Fatal(err)
		}
	}
	var todayHash, yesterdayHash []byte
	if err := e.tdb.Super.QueryRow(ctx, `SELECT
		analytics_browser_visitor_hash($1,$3,'192.0.2.22',$4),
		analytics_browser_visitor_hash($2,$3,'192.0.2.22',$4)`,
		today, yesterday, e.site, humanUA).Scan(&todayHash, &yesterdayHash); err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(todayHash, yesterdayHash) || len(todayHash) != 16 || len(yesterdayHash) != 16 {
		t.Fatal("visitor digest did not rotate across UTC days")
	}
	for i := 0; i < 2; i++ {
		e.rollup(t, ctx)
	}
	code, report := e.acquisition(t, e.site, "signup_created")
	if code != 200 || report.Visits != 2 || report.MatchedVisits != 1 || report.UnmatchedEvents != 1 {
		t.Fatalf("UTC acquisition: %d %+v", code, report)
	}
	if len(report.LandingPages) != 2 || report.LandingPages[0].Path != "/today-entry" ||
		report.LandingPages[0].MatchedVisits != 1 || report.LandingPages[1].Path != "/yesterday-entry" ||
		report.LandingPages[1].MatchedVisits != 0 {
		t.Fatalf("entries: %+v", report.LandingPages)
	}
}

func TestAcquisitionAndSigningScopeAcrossBusinesses(t *testing.T) {
	ctx, e := newEnv(t)
	e.collectAcquisitionBucket(t, ctx, timeNow())
	e.collectFull(t, "/entry", "google.com", "", humanUA, "192.0.2.52")
	e.rollup(t, ctx)
	originalBiz, principal, originalSite, originalKey := e.biz, e.prin, e.site, e.key
	e.seedTenant(t, ctx)
	foreign, err := telemetry.NewService(e.tdb.App, nil).CreateClient(
		ctx, e.prin, e.biz, telemetry.KindAnalytics, "Foreign", false, []string{"https://foreign.example"},
	)
	if err != nil {
		t.Fatal(err)
	}
	foreignBiz, foreignSite := e.biz, foreign.ID
	e.biz, e.prin, e.site, e.key = originalBiz, principal, originalSite, originalKey
	srv, svc, _ := linkedAnalyticsServer(t, e)

	for _, site := range []uuid.UUID{foreignSite, uuid.New()} {
		if code, _ := e.acquisition(t, site, ""); code != 404 {
			t.Fatalf("acquisition scope: %d", code)
		}
	}
	for _, method := range []string{http.MethodGet, http.MethodPost, http.MethodDelete} {
		code, missing := signingRequest(t, srv.URL, method, e.biz, uuid.New())
		got, foreign := signingRequest(t, srv.URL, method, e.biz, foreignSite)
		if code != 404 || got != code || missing != foreign {
			t.Fatalf("%s scope mismatch: %d %s / %d %s", method, code, missing, got, foreign)
		}
	}

	secret, err := svc.SetBrowserSigning(ctx, e.prin, e.biz, e.site, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.tdb.Super.Exec(ctx, `INSERT INTO membership (principal_id,business_id,tenant_root_id,role_id,granted_at)
		SELECT $1,$2,$2,id,now() FROM role WHERE tenant_root_id IS NULL AND key = 'owner'`, principal, foreignBiz); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.MoveClient(ctx, principal, originalBiz, originalSite, foreignBiz); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.acquisition(t, originalSite, ""); code != 404 {
		t.Fatalf("old owner acquisition %d", code)
	}
	e.biz = foreignBiz
	if code, report := e.acquisition(t, originalSite, ""); code != 200 || report.Visits != 1 {
		t.Fatalf("moved acquisition %d %+v", code, report)
	}
	if code, body := signingRequest(t, srv.URL, http.MethodGet, foreignBiz, originalSite); code != 200 || !strings.Contains(body, `"enabled":false`) {
		t.Fatalf("moved signing status %d %s", code, body)
	}
	if code, _ := postBrowserLinked(t, srv.URL, "/api/v1/telemetry/ingest/"+originalKey, secret,
		linkedEventBody(t, "signup_created", "192.0.2.52", humanUA, time.Now()), time.Now()); code != 401 {
		t.Fatalf("old owner forwarding %d", code)
	}
}

func TestAcquisitionSigningWireFailuresAndRollupCoverage(t *testing.T) {
	ctx, e := newEnv(t)
	code, report := e.acquisition(t, e.site, "")
	if code != 200 || report.DataAsOf != nil || len(report.Series) != 0 || report.CoverageFrom == "" {
		t.Fatalf("incorrect pre-coverage state: %d %+v", code, report)
	}
	srv, svc, logs := linkedAnalyticsServer(t, e)
	secret, err := svc.SetBrowserSigning(ctx, e.prin, e.biz, e.site, true)
	if err != nil {
		t.Fatal(err)
	}
	target := "/api/v1/telemetry/ingest/" + e.key
	const privateIP = "192.0.2.22"
	body := linkedEventBody(t, "signup_created", privateIP, humanUA, time.Now())
	for _, tc := range []struct {
		secret string
		at     time.Time
	}{
		{"", time.Now()},
		{"mfs_invalid", time.Now()},
		{secret, time.Now().Add(-6 * time.Minute)},
	} {
		if code, resp := postBrowserLinked(t, srv.URL, target, tc.secret, body, tc.at); code != 401 ||
			resp != "{\"error\":\"unauthorized\"}\n" {
			t.Fatalf("signature status %d %s", code, resp)
		}
	}

	if code, resp := postBrowserLinked(t, srv.URL, target, secret, linkedEventBody(t, "signup_created",
		strings.Repeat("x", 46), humanUA, time.Now()), time.Now()); code != 202 || resp != "{\"accepted\":0,\"dropped\":1}\n" {
		t.Fatalf("malformed context status %d %s", code, resp)
	}
	dnt := browserLinkedRequest(t, srv.URL, target, secret, body, time.Now())
	dnt.Header.Set("DNT", "1")
	if code, resp := sendAnalyticsRequest(t, dnt); code != 202 || resp != "{\"accepted\":0,\"dropped\":1}\n" {
		t.Fatalf("DNT forwarding status %d %s", code, resp)
	}
	if code, _ := postBrowserLinked(t, srv.URL, target, secret, bytes.Repeat([]byte(" "), (256<<10)+1), time.Now()); code != 413 {
		t.Fatalf("oversized body status %d", code)
	}

	// Make an insert fail after the hash boundary and verify application error output.
	if _, err := e.tdb.Super.Exec(ctx, `ALTER TABLE analytics_event ADD CONSTRAINT fixture_insertion_failure CHECK (name <> 'signup_created')`); err != nil {
		t.Fatal(err)
	}
	if code, resp := postBrowserLinked(t, srv.URL, target, secret, body, time.Now()); code != 500 || resp != "{\"error\":\"ingest_failed\"}\n" {
		t.Fatalf("failed write %d %s", code, resp)
	}
	if strings.Contains(logs.String(), privateIP) || strings.Contains(logs.String(), humanUA) {
		t.Fatal("failed insert logged identifying inputs")
	}
	if code, _ := signingRequest(t, srv.URL, http.MethodDelete, e.biz, e.site); code != 200 {
		t.Fatalf("disable signing %d", code)
	}
	if code, _ := postBrowserLinked(t, srv.URL, target, secret, body, time.Now()); code != 401 {
		t.Fatalf("revoked signing status %d", code)
	}
}

func TestAcquisitionMigrationRollsBackWithExistingEvents(t *testing.T) {
	ctx, e := newEnv(t)
	e.collectAcquisitionBucket(t, ctx, timeNow())
	e.collectFull(t, "/before", "", "", humanUA, "192.0.2.14")
	e.rollup(t, ctx)
	for _, migration := range []string{
		"0161_analytics_search_console.down.sql",
		"0160_analytics_goals_drilldowns.down.sql",
		"0159_analytics_acquisition.down.sql",
		"0159_analytics_acquisition.up.sql",
		"0160_analytics_goals_drilldowns.up.sql",
		"0161_analytics_search_console.up.sql",
	} {
		sql, err := migrations.FS.ReadFile(migration)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.tdb.Super.Exec(ctx, string(sql), pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("migration %s: %v", migration, err)
		}
		if migration == "0159_analytics_acquisition.down.sql" {
			var written int
			if err := e.tdb.App.Pool().QueryRow(ctx,
				"SELECT analytics_collect($1,'/downgraded','','192.0.2.14','test browser',false,'','','','','','','','{}','https://garden.gg')",
				e.key).Scan(&written); err != nil || written != 1 {
				t.Fatalf("legacy collector after downgrade: %d %v", written, err)
			}
		}
	}
	var events int
	if err := e.tdb.Super.QueryRow(ctx, "SELECT count(*) FROM analytics_event WHERE client_id=$1", e.site).
		Scan(&events); err != nil || events != 2 {
		t.Fatalf("raw pageviews after round trip: %d %v", events, err)
	}
	e.collectAcquisitionBucket(t, ctx, timeNow())
	e.collectFull(t, "/after", "", "", humanUA, "192.0.2.14")
	e.rollup(t, ctx)
	code, report := e.acquisition(t, e.site, "")
	if code != 200 || len(report.LandingPages) != 1 || report.LandingPages[0].Path != "/after" {
		t.Fatalf("coverage after re-upgrade: %d %+v", code, report)
	}
}

func TestSearchConsoleOriginIsCapturedWithoutChangingVisitorHash(t *testing.T) {
	ctx, e := newEnv(t)
	if _, err := e.tdb.Super.Exec(ctx, `UPDATE telemetry_client
		SET allowed_origins=ARRAY['https://garden.example','https://app.garden.example'] WHERE id=$1`, e.site); err != nil {
		t.Fatal(err)
	}
	for _, origin := range []string{"https://garden.example", "https://app.garden.example"} {
		if got := e.collectWithOrigins(t, e.key, "/origin-check", "www.google.com", humanUA, "203.0.113.77", []string{origin}); got != 204 {
			t.Fatalf("collector returned %d", got)
		}
	}
	var origins, hashes, days int
	if err := e.tdb.Super.QueryRow(ctx, `SELECT count(DISTINCT browser_origin),count(DISTINCT visitor_hash),
		count(DISTINCT (occurred_at AT TIME ZONE 'UTC')::date) FROM analytics_event
		WHERE client_id=$1 AND path='/origin-check'`, e.site).Scan(&origins, &hashes, &days); err != nil {
		t.Fatal(err)
	}
	if origins != 2 || hashes != days {
		t.Fatalf("origins %d, visitor hashes %d, UTC days %d", origins, hashes, days)
	}
}
