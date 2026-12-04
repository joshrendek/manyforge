package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/analytics"
	appdb "github.com/manyforge/manyforge/internal/platform/db"
	"github.com/manyforge/manyforge/internal/platform/httpx"
	"github.com/manyforge/manyforge/internal/platform/observability"
)

type linkedAnalyticsEvent struct {
	Name       string    `json:"name"`
	OccurredAt time.Time `json:"occurred_at"`
	Browser    struct {
		IP        string `json:"ip"`
		UserAgent string `json:"user_agent"`
	} `json:"browser_context"`
}

// readObject walks one JSON object without applying Go's usual last-key-wins semantics.
func readObject(raw []byte, visit func(string, json.RawMessage)) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	unique := true
	for d.More() {
		field, err := d.Token()
		if err != nil {
			return false
		}
		key, ok := field.(string)
		if !ok {
			return false
		}
		if folded := strings.ToLower(key); seen[folded] {
			unique = false
		} else {
			seen[folded] = true
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return false
		}
		visit(key, value)
	}
	_, err = d.Token()
	return unique && err == nil
}

func readLinkedBatch(body []byte) (events []json.RawMessage, linked, mixed, valid bool) {
	fieldsOK := true
	unique := readObject(body, func(key string, raw json.RawMessage) {
		if !strings.EqualFold(key, "analytics") {
			fieldsOK = false
			return
		}
		if key != "analytics" {
			fieldsOK = false
		}
		var entries []json.RawMessage
		if err := json.Unmarshal(raw, &entries); err != nil {
			fieldsOK = false
			return
		}
		for _, entry := range entries {
			hasContext := false
			readObject(entry, func(k string, _ json.RawMessage) {
				if strings.EqualFold(k, "browser_context") {
					hasContext = true
				}
			})
			linked = linked || hasContext
			mixed = mixed || !hasContext
		}
		events = append(events, entries...)
	})
	return events, linked, mixed, unique && fieldsOK && utf8.Valid(body) && json.Valid(body)
}

func parseLinkedEvent(raw json.RawMessage) (linkedAnalyticsEvent, bool) {
	var e linkedAnalyticsEvent
	fieldsOK := true
	contextOK := false
	unique := readObject(raw, func(k string, v json.RawMessage) {
		switch k {
		case "name", "occurred_at":
		case "browser_context":
			contextOK = readObject(v, func(key string, _ json.RawMessage) {
				fieldsOK = fieldsOK && (key == "ip" || key == "user_agent")
			})
		default:
			fieldsOK = false
		}
	})
	if !unique || !fieldsOK || !contextOK || json.Unmarshal(raw, &e) != nil {
		return e, false
	}
	e.Name = analytics.NormalizeEventName(e.Name)
	e.Browser.IP = analytics.VisitorIP(e.Browser.IP)
	return e, e.Name != "" && e.Browser.IP != "" && !e.OccurredAt.IsZero() &&
		analytics.ValidForwardedUserAgent(e.Browser.UserAgent)
}

func (h *PublicHandler) ingestBrowserLinked(
	w http.ResponseWriter,
	r *http.Request,
	client resolvedClient,
	key string,
	body []byte,
	rawEvents []json.RawMessage,
	mixed, valid bool,
) {
	ctx := r.Context()
	if client.kind != KindAnalytics {
		h.rejectBrowserLinked(w, r, client.id, "signer_not_found")
		return
	}
	if h.Sealer == nil {
		h.rejectBrowserLinked(w, r, client.id, "sealer_unavailable")
		return
	}
	var version uuid.UUID
	var sealed string
	err := h.DB.WithTx(ctx, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, "SELECT sealed_secret, version FROM telemetry_resolve_browser_signer($1)", key).
			Scan(&sealed, &version)
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		h.rejectBrowserLinked(w, r, client.id, "signer_not_found")
		return
	case err != nil:
		h.rejectBrowserLinked(w, r, client.id, "signer_query_error")
		return
	}
	secret, err := h.Sealer.Open(sealed)
	if err != nil {
		h.rejectBrowserLinked(w, r, client.id, "secret_open_failed")
		return
	}
	if err := verifyTelemetrySignature(r.Header.Get("X-Telemetry-Signature"), string(secret),
		r.Method, r.URL.RequestURI(), body, time.Now()); err != nil {
		h.rejectBrowserLinked(w, r, client.id, "signature_mismatch")
		return
	}

	switch {
	case !valid:
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_body"})
		return
	case mixed:
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "mixed_analytics_batch"})
		return
	case len(rawEvents) > maxBatchEvents:
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "batch_too_large"})
		return
	case r.Header.Get("DNT") == "1":
		httpx.WriteJSON(w, http.StatusAccepted, ingestResponse{Dropped: len(rawEvents)})
		return
	}
	batch := linkedEventBatch{}
	for _, raw := range rawEvents {
		if e, ok := parseLinkedEvent(raw); ok {
			batch.append(e)
		}
	}
	var accepted int
	if len(batch.names) != 0 {
		accepted, err = h.storeBrowserLinked(ctx, key, version, batch)
	}
	if err != nil {
		// The driver error can contain bind parameter context. Keep diagnostics categorical.
		h.Logger.ErrorContext(ctx, "browser-linked analytics ingest failed")
		httpx.WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "ingest_failed"})
		return
	}
	if accepted < 0 {
		h.rejectBrowserLinked(w, r, client.id, "signer_changed")
		return
	}
	h.Metrics.Add(observability.MetricTelemetryIngestAccepted, int64(accepted))
	httpx.WriteJSON(w, http.StatusAccepted, ingestResponse{Accepted: accepted, Dropped: len(rawEvents) - accepted})
}

// Keep the public response uniform. Driver errors and request values can contain
// credentials or browser context, so only record a fixed reason and internal IDs.
func (h *PublicHandler) rejectBrowserLinked(w http.ResponseWriter, r *http.Request, clientID uuid.UUID, reason string) {
	logger := h.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.WarnContext(r.Context(), "browser-linked analytics authorization rejected",
		"reason", reason, "client_id", clientID, "request_id", httpx.RequestIDFromContext(r.Context()))
	h.unauthorized(w)
}

type linkedEventBatch struct {
	names      []string
	times      []time.Time
	ips        []string
	userAgents []string
	botFlags   []bool
}

func (b *linkedEventBatch) append(e linkedAnalyticsEvent) {
	b.names = append(b.names, e.Name)
	b.times = append(b.times, e.OccurredAt)
	b.ips = append(b.ips, e.Browser.IP)
	b.userAgents = append(b.userAgents, e.Browser.UserAgent)
	b.botFlags = append(b.botFlags, analytics.IsBot(e.Browser.UserAgent))
}

func (h *PublicHandler) storeBrowserLinked(ctx context.Context, key string, version uuid.UUID, b linkedEventBatch) (int, error) {
	var n int
	err := h.DB.WithTx(ctx, func(tx pgx.Tx) error {
		if err := appdb.ProtectBindParameters(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, "SELECT telemetry_ingest_linked_analytics($1,$2,$3,$4,$5,$6,$7)",
			pgx.QueryExecModeExec, key, version.String(), b.names, b.times, b.ips, b.userAgents, b.botFlags).Scan(&n)
	})
	return n, err
}
