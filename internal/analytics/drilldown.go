package analytics

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/platform/errs"
	"github.com/manyforge/manyforge/internal/platform/httpx"
)

// nil country selects every country. The empty country selects visits whose country is unknown.
type reportFilters struct {
	country *string
	channel string
	landing string
}

func filtersFromRequest(r *http.Request) (reportFilters, bool) {
	q := r.URL.Query()
	f := reportFilters{channel: q.Get("channel"), landing: q.Get("landing_path")}
	if f.channel != "" {
		switch f.channel {
		case "paid", "ai_assistant", "organic_search", "social", "referral", "direct":
		default:
			return f, false
		}
	}
	if f.landing != "" && !validReportPath(f.landing) {
		return f, false
	}
	if c := q.Get("country"); c != "" {
		if c == "unknown" {
			c = ""
		} else {
			c = cloudflareCountry(true, []string{c})
			if c == "" {
				return f, false
			}
		}
		f.country = &c
	}
	return f, true
}

func (f reportFilters) active() bool { return f.country != nil || f.channel != "" || f.landing != "" }

func validReportPath(path string) bool {
	return len(path) <= maxPathLen && strings.HasPrefix(path, "/") && utf8.ValidString(path) &&
		strings.IndexFunc(path, unicode.IsControl) < 0 && path == normalizePath(path)
}

func reportRange(r *http.Request) (time.Time, time.Time, bool) {
	days := defaultRangeDays
	if s := r.URL.Query().Get("days"); s != "" {
		var err error
		days, err = strconv.Atoi(s)
		if err != nil || days < 1 || days > acquisitionDays {
			return time.Time{}, time.Time{}, false
		}
	}
	to := time.Now().UTC().Truncate(24 * time.Hour)
	return to.AddDate(0, 0, 1-days), to, true
}

const reportSite = `SELECT id, tenant_root_id, business_id
    FROM telemetry_client
    WHERE business_id=$1 AND id=$2 AND kind='analytics'
      AND business_id IN (
          SELECT business_id FROM businesses_with_permission(current_principal(),'telemetry.read')
      )`

// Use the effective raw retention date for coverage as the window moves. The processed watermark
// may initially be the future start of acquisition coverage. No day is measured until it advances.
const segmentMeta = `SELECT greatest(
      (c.watermark_ingested_at AT TIME ZONE 'UTC')::date,(now() AT TIME ZONE 'UTC')::date-89
    ) AS coverage,
    CASE WHEN isfinite(w.updated_at) AND w.watermark_ingested_at >= c.watermark_ingested_at
         THEN least(now(),w.watermark_ingested_at) END AS data_as_of
    FROM rollup_state c CROSS JOIN rollup_state w
    WHERE c.rollup_name='analytics_acquisition_coverage' AND w.rollup_name='analytics_segments'`

const segmentFacts = `SELECT d.bucket_date,d.country,d.channel,d.landing_path,d.dimension,d.value,d.hits,d.visitors
    FROM analytics_segment_daily d
    JOIN site s ON (s.tenant_root_id,s.business_id,s.id)=(d.tenant_root_id,d.business_id,d.client_id)
    CROSS JOIN meta
    WHERE d.bucket_date BETWEEN greatest($3::date,meta.coverage)
                          AND least($4::date,((meta.data_as_of - interval '1 microsecond') AT TIME ZONE 'UTC')::date)
      AND meta.data_as_of IS NOT NULL
      AND ($5::text IS NULL OR d.country=$5)
      AND ($6::text='' OR d.channel=$6)
      AND ($7::text='' OR d.landing_path=$7)`

type filteredDay struct {
	DayPoint
	Direct int64 `json:"direct"`
}

type filteredBreakdown struct {
	ValueCount
	Dimension string `json:"dimension"`
}

type filteredSummaryRows struct {
	Coverage   string              `json:"coverage"`
	DataAsOf   *time.Time          `json:"data_as_of"`
	Days       []filteredDay       `json:"days"`
	Breakdowns []filteredBreakdown `json:"breakdowns"`
	Rules      []PropertyBreakdown `json:"rules"`
}

const filteredSummaryQuery = `
WITH site AS (` + reportSite + `), meta AS (` + segmentMeta + `),
facts AS MATERIALIZED (` + segmentFacts + `),
daily AS (
    SELECT bucket_date AS date,
           coalesce(sum(hits) FILTER (WHERE dimension='total'),0) AS pageviews,
           coalesce(sum(visitors) FILTER (WHERE dimension='total'),0) AS visitors,
           coalesce(sum(hits) FILTER (WHERE dimension='referrer' AND value=''),0) AS direct
    FROM facts WHERE dimension IN ('total','referrer') GROUP BY bucket_date
),
panel_days AS (
    SELECT dimension,value,bucket_date,sum(hits) AS hits,sum(visitors) AS visitors
    FROM facts
    WHERE bucket_date >= $8::date AND dimension<>'total' AND (dimension<>'referrer' OR value<>'')
    GROUP BY dimension,value,bucket_date
),
panels AS (
    SELECT dimension,value,sum(hits) AS pageviews,max(visitors) AS visitors,
           row_number() OVER (PARTITION BY dimension ORDER BY sum(hits) DESC,value) AS rank
    FROM panel_days GROUP BY dimension,value
),
rules AS (
    SELECT r.id AS rule_id,r.event_name,r.property_key,r.label,'[]'::jsonb AS values
    FROM analytics_property_rule r JOIN site s
      ON (s.tenant_root_id,s.business_id,s.id)=(r.tenant_root_id,r.business_id,r.client_id)
)
SELECT jsonb_build_object(
    'coverage',meta.coverage,'data_as_of',meta.data_as_of,
    'days',coalesce((SELECT jsonb_agg(to_jsonb(d) ORDER BY date) FROM daily d),'[]'::jsonb),
    'breakdowns',coalesce((SELECT jsonb_agg(to_jsonb(p) - 'rank' ORDER BY dimension,rank)
        FROM panels p WHERE rank <= $9),'[]'::jsonb),
    'rules',coalesce((SELECT jsonb_agg(to_jsonb(r) ORDER BY event_name,property_key) FROM rules r),'[]'::jsonb)
)
FROM site CROSS JOIN meta
`

func (s *Service) filteredSummary(ctx context.Context, principal, business, site uuid.UUID,
	from, to time.Time, f reportFilters,
) (Summary, error) {
	previousTo := from.AddDate(0, 0, -1)
	previousFrom := previousTo.Add(-to.Sub(from))
	var data filteredSummaryRows
	err := s.DB.WithPrincipal(ctx, principal, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, filteredSummaryQuery, business, site, previousFrom, to,
			f.country, f.channel, f.landing, from, topN).Scan(&data)
	})
	if err != nil {
		return Summary{}, mapErr(err)
	}

	coverage, _ := time.Parse(time.DateOnly, data.Coverage)
	out := Summary{
		From: from.Format(time.DateOnly), To: to.Format(time.DateOnly),
		Series: []DayPoint{}, TopPages: []PathCount{}, TopReferrers: []HostCount{},
		Breakdowns: map[string][]ValueCount{}, PropertyBreakdowns: data.Rules,
		CoverageFrom: &data.Coverage,
		Comparison:   SummaryComparison{From: previousFrom.Format(time.DateOnly), To: previousTo.Format(time.DateOnly)},
	}
	for _, dim := range knownDimensions {
		out.Breakdowns[dim] = []ValueCount{}
	}
	properties := make(map[string]int, len(data.Rules))
	for i, rule := range data.Rules {
		properties["property:"+rule.RuleID.String()] = i
	}
	for _, b := range data.Breakdowns {
		switch b.Dimension {
		case "page":
			out.TopPages = append(out.TopPages, PathCount{Path: b.Value, Pageviews: b.Pageviews, Visitors: b.Visitors})
		case "referrer":
			out.TopReferrers = append(out.TopReferrers, HostCount{Host: b.Value, Pageviews: b.Pageviews, Visitors: b.Visitors})
		default:
			if i, ok := properties[b.Dimension]; ok {
				props := &out.PropertyBreakdowns[i]
				props.Values = append(props.Values, PropertyValueCount{Value: b.Value, Events: b.Pageviews, Visitors: b.Visitors})
			} else if _, ok := out.Breakdowns[b.Dimension]; ok {
				out.Breakdowns[b.Dimension] = append(out.Breakdowns[b.Dimension], b.ValueCount)
			}
		}
	}
	if data.DataAsOf == nil {
		complete := false
		out.Comparison.Complete = &complete
		return out, nil
	}
	freshness := data.DataAsOf.UTC().Format(time.RFC3339)
	out.DataAsOf = &freshness
	through := data.DataAsOf.UTC().Add(-time.Microsecond).Truncate(24 * time.Hour)
	var current, previous []DayPoint
	for _, point := range data.Days {
		if point.Date < out.From {
			previous = append(previous, point.DayPoint)
			out.Comparison.DirectPageviews += point.Direct
		} else {
			current = append(current, point.DayPoint)
			out.DirectPageviews += point.Direct
		}
	}
	out.Series = measuredSeries(current, maxTime(from, coverage), minTime(to, through))
	prior := measuredSeries(previous, maxTime(previousFrom, coverage), minTime(previousTo, through))
	out.Pageviews, out.Visitors, out.AverageDailyVisitors = seriesMetrics(out.Series)
	out.DirectShare = percent(out.DirectPageviews, out.Pageviews)
	out.Comparison.Pageviews, _, out.Comparison.AverageDailyVisitors = seriesMetrics(prior)
	out.Comparison.DirectShare = percent(out.Comparison.DirectPageviews, out.Comparison.Pageviews)
	complete := !coverage.After(previousFrom) && !through.Before(to)
	out.Comparison.Complete = &complete
	if complete {
		out.Comparison.PageviewsChangePercent = percentChange(float64(out.Pageviews), float64(out.Comparison.Pageviews))
		out.Comparison.AverageDailyVisitorsChangePercent = percentChange(out.AverageDailyVisitors, out.Comparison.AverageDailyVisitors)
		points := out.DirectShare - out.Comparison.DirectShare
		out.Comparison.DirectShareChangePercentagePoints = points
	}
	return out, nil
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func measuredSeries(points []DayPoint, from, to time.Time) []DayPoint {
	if to.Before(from) {
		return []DayPoint{}
	}
	return completeDailySeries(points, from, to)
}

type pageCountryReport struct {
	CoverageFrom string        `json:"coverage_from"`
	DataAsOf     *time.Time    `json:"data_as_of"`
	Rows         []pageCountry `json:"rows"`
	Measured     bool          `json:"measured"`
}

type pageCountry struct {
	Country   string  `json:"country"`
	Path      string  `json:"path"`
	Pageviews int64   `json:"pageviews"`
	Visitors  int64   `json:"visitors"`
	Share     float64 `json:"share"`
}

const pagesByCountryQuery = `
WITH site AS (` + reportSite + `), meta AS (` + segmentMeta + `), facts AS (` + segmentFacts + `),
daily AS (
    SELECT country,value,bucket_date,sum(hits) AS views,sum(visitors) AS visitors
    FROM facts WHERE dimension='page' GROUP BY country,value,bucket_date
),
ranked AS (
    SELECT country,value AS path,sum(views) AS pageviews,max(visitors) AS visitors,
           100 * sum(views) / sum(sum(views)) OVER () AS share
    FROM daily GROUP BY country,value ORDER BY pageviews DESC,country,path LIMIT $8
)
SELECT jsonb_build_object('coverage_from',meta.coverage,'data_as_of',meta.data_as_of,
    'measured',coalesce(((meta.data_as_of - interval '1 microsecond') AT TIME ZONE 'UTC')::date
        >= greatest($3::date,meta.coverage),false),
    'rows',coalesce((SELECT jsonb_agg(to_jsonb(r) ORDER BY pageviews DESC,country,path) FROM ranked r),'[]'::jsonb))
FROM site CROSS JOIN meta
`

func (h *Handler) pagesByCountry(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	f, valid := filtersFromRequest(r)
	from, to, validRange := reportRange(r)
	if !valid || !validRange {
		httpx.WriteError(w, r, errs.ErrValidation)
		return
	}
	var report pageCountryReport
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	err := h.Svc.DB.WithPrincipal(ctx, principal, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, pagesByCountryQuery, business, site, from, to, f.country, f.channel, f.landing, topN).Scan(&report)
	})
	if err != nil {
		httpx.WriteError(w, r, mapErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}
