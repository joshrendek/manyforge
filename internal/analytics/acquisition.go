package analytics

import (
	"context"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/platform/errs"
	"github.com/manyforge/manyforge/internal/platform/httpx"
)

const acquisitionDays = 90

type AcquisitionReport struct {
	From            string               `json:"from"`
	To              string               `json:"to"`
	Timezone        string               `json:"timezone"`
	CoverageFrom    string               `json:"coverage_from"`
	DataAsOf        *time.Time           `json:"data_as_of"`
	Visits          int64                `json:"visits"`
	Series          []AcquisitionDay     `json:"series"`
	LandingPages    []AcquisitionLanding `json:"landing_pages"`
	LandingCount    int64                `json:"landing_count"`
	Channels        []AcquisitionChannel `json:"channels"`
	EventNames      []string             `json:"event_names"`
	EventName       string               `json:"event_name"`
	MatchedEvents   int64                `json:"matched_events"`
	MatchedVisits   int64                `json:"matched_visits"`
	UnmatchedEvents int64                `json:"unmatched_events"`
}

type AcquisitionDay struct {
	Date   string `json:"date"`
	Visits int64  `json:"visits"`
}

type AcquisitionLanding struct {
	Path          string                `json:"path"`
	Visits        int64                 `json:"visits"`
	MatchedVisits int64                 `json:"matched_visits"`
	Referrers     []AcquisitionReferrer `json:"referrers"`
	ReferrerCount int64                 `json:"referrer_count"`
}

type AcquisitionReferrer struct {
	Host          string `json:"host"`
	Visits        int64  `json:"visits"`
	MatchedVisits int64  `json:"matched_visits"`
}

type AcquisitionChannel struct {
	Channel       string `json:"channel"`
	Visits        int64  `json:"visits"`
	Visitors      int64  `json:"visitors"`
	MatchedVisits int64  `json:"matched_visits"`
}

// The one statement keeps the report, its ownership check and its watermark in one snapshot.
// Aggregate rows contain one visit per cohort, so summing these cells needs no visitor identifier.
const acquisitionQuery = `
WITH site AS (
    SELECT id, tenant_root_id, business_id FROM telemetry_client
    WHERE business_id = $1 AND id = $2 AND kind = 'analytics'
      AND business_id IN (
          SELECT business_id FROM businesses_with_permission(current_principal(), 'telemetry.read')
      )
), meta AS (
    SELECT (c.watermark_ingested_at AT TIME ZONE 'UTC')::date AS coverage,
           CASE WHEN w.watermark_ingested_at >= c.watermark_ingested_at THEN w.watermark_ingested_at END AS data_as_of
    FROM rollup_state c CROSS JOIN rollup_state w
    WHERE c.rollup_name = 'analytics_acquisition_coverage' AND w.rollup_name = 'analytics_acquisition'
), available AS MATERIALIZED (
    SELECT a.bucket_date, a.landing_path, a.referrer_host, a.channel, a.event_name, a.visits, a.event_hits
    FROM analytics_acquisition_daily a
    JOIN site s ON s.id = a.client_id AND s.tenant_root_id = a.tenant_root_id AND s.business_id = a.business_id
    WHERE a.bucket_date BETWEEN $3 AND $4
      AND ($7::text IS NULL OR a.country=$7)
      AND ($8::text='' OR a.channel=$8)
      AND ($9::text='' OR a.landing_path=$9)
      AND (($7 IS NULL AND $8='' AND $9='') OR a.landing_path<>'')
), facts AS MATERIALIZED (
    SELECT * FROM available WHERE event_name IN ('', $5)
), totals AS (
    SELECT coalesce(sum(visits) FILTER (WHERE event_name = ''), 0) AS visits,
           coalesce(sum(visits) FILTER (WHERE event_name <> ''), 0) AS matched_visits,
           coalesce(sum(event_hits) FILTER (WHERE landing_path <> ''), 0) AS matched_events,
           coalesce(sum(event_hits) FILTER (WHERE landing_path = ''), 0) AS unmatched_events
    FROM facts
), ranked_landings AS MATERIALIZED (
    SELECT landing_path AS path,
           sum(visits) FILTER (WHERE event_name = '') AS visits,
           coalesce(sum(visits) FILTER (WHERE event_name <> ''), 0) AS matched_visits,
           count(*) OVER () AS landing_count
    FROM facts WHERE landing_path <> ''
    GROUP BY landing_path ORDER BY visits DESC, landing_path LIMIT $6
), ranked_referrers AS (
    SELECT f.landing_path, f.referrer_host AS host,
           sum(f.visits) FILTER (WHERE f.event_name = '') AS visits,
           coalesce(sum(f.visits) FILTER (WHERE f.event_name <> ''), 0) AS matched_visits
    FROM facts f JOIN ranked_landings l ON l.path = f.landing_path
    GROUP BY f.landing_path, f.referrer_host
), landings AS (
    SELECT l.path, l.visits, l.matched_visits, r.referrers, r.referrer_count
    FROM ranked_landings l
    CROSS JOIN LATERAL (
        SELECT coalesce(jsonb_agg(to_jsonb(rows) - 'row_count' ORDER BY rows.visits DESC, rows.host),
                        '[]'::jsonb) AS referrers,
               coalesce(max(row_count), 0) AS referrer_count
        FROM (
            SELECT host, visits, matched_visits, count(*) OVER () AS row_count
            FROM ranked_referrers WHERE landing_path = l.path
            ORDER BY visits DESC, host LIMIT $6
        ) rows
    ) r
), channels AS (
    SELECT channel, sum(visits) FILTER (WHERE event_name = '') AS visits,
           sum(visits) FILTER (WHERE event_name = '') AS visitors,
           coalesce(sum(visits) FILTER (WHERE event_name <> ''), 0) AS matched_visits
    FROM facts WHERE channel <> '' GROUP BY channel
), daily AS (
    SELECT bucket_date, sum(visits) AS visits
    FROM facts WHERE event_name = '' GROUP BY bucket_date
), event_names AS (
    SELECT event_name, sum(event_hits) AS hits
    FROM available WHERE event_name <> '' GROUP BY event_name
    ORDER BY hits DESC, event_name LIMIT $6
)
SELECT jsonb_build_object(
    'from', $3, 'to', $4, 'timezone', 'UTC', 'coverage_from', meta.coverage,
    'data_as_of', to_char(meta.data_as_of AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS"Z"'),
    'visits', totals.visits, 'event_name', $5,
    'matched_visits', totals.matched_visits, 'matched_events', totals.matched_events,
    'unmatched_events', totals.unmatched_events,
    'landing_count', coalesce((SELECT max(landing_count) FROM ranked_landings), 0),
    'landing_pages', coalesce((SELECT jsonb_agg(to_jsonb(l) ORDER BY l.visits DESC, l.path) FROM landings l), '[]'::jsonb),
    'channels', coalesce((SELECT jsonb_agg(to_jsonb(c) ORDER BY c.visits DESC, c.channel) FROM channels c), '[]'::jsonb),
    'series', coalesce((
        SELECT jsonb_agg(jsonb_build_object('date', days.day::date, 'visits', coalesce(daily.visits, 0)) ORDER BY days.day)
        FROM generate_series(greatest($3, meta.coverage)::timestamp,
            least($4, (meta.data_as_of AT TIME ZONE 'UTC')::date)::timestamp, interval '1 day') days(day)
        LEFT JOIN daily ON daily.bucket_date = days.day::date
        WHERE meta.data_as_of IS NOT NULL
    ), '[]'::jsonb),
    'event_names', coalesce((SELECT jsonb_agg(event_name ORDER BY hits DESC, event_name) FROM event_names), '[]'::jsonb)
)
FROM site CROSS JOIN meta CROSS JOIN totals
`

func (h *Handler) acquisition(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	from, to, validRange := reportRange(r)
	filters, validFilters := filtersFromRequest(r)
	eventName := r.URL.Query().Get("event_name")
	if !validRange {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_days"})
		return
	}
	if eventName != "" && eventName != NormalizeEventName(eventName) {
		httpx.WriteJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_event_name"})
		return
	}
	if !validFilters {
		httpx.WriteError(w, r, errs.ErrValidation)
		return
	}
	var report AcquisitionReport
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	err := h.Svc.DB.WithPrincipal(ctx, principal, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, acquisitionQuery, business, site, from, to, eventName, topN, filters.country, filters.channel, filters.landing).Scan(&report)
	})
	if err != nil {
		httpx.WriteError(w, r, mapErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}
