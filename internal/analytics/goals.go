package analytics

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/manyforge/manyforge/internal/platform/errs"
	"github.com/manyforge/manyforge/internal/platform/httpx"
)

type goal struct {
	ID         uuid.UUID  `json:"id"`
	Name       string     `json:"name"`
	Kind       string     `json:"kind"`
	Matcher    string     `json:"matcher"`
	EnabledAt  time.Time  `json:"enabled_at"`
	ArchivedAt *time.Time `json:"archived_at"`
}

type funnel struct {
	ID           uuid.UUID `json:"id"`
	FirstGoalID  uuid.UUID `json:"first_goal_id"`
	SecondGoalID uuid.UUID `json:"second_goal_id"`
	EnabledAt    time.Time `json:"enabled_at"`
}

type goalSettings struct {
	Goals     []goal  `json:"goals"`
	Funnel    *funnel `json:"funnel"`
	MoreGoals bool    `json:"more_goals"`
}

const goalFields = "id,name,kind,matcher,enabled_at,archived_at"

const goalSettingsQuery = `WITH site AS (` + reportSite + `),
goals AS (
    SELECT g.id,g.name,g.kind,g.matcher,g.enabled_at,g.archived_at,count(*) OVER () AS total
    FROM analytics_goal g JOIN site s
      ON (g.tenant_root_id,g.business_id,g.client_id)=(s.tenant_root_id,s.business_id,s.id)
    ORDER BY g.archived_at IS NULL DESC,g.enabled_at DESC,g.id LIMIT 100
)
SELECT jsonb_build_object(
    'goals',coalesce((SELECT jsonb_agg(to_jsonb(g) - 'total'
        ORDER BY g.archived_at IS NULL DESC,g.enabled_at DESC,g.id) FROM goals g),'[]'::jsonb),
    'more_goals',coalesce((SELECT max(total)>100 FROM goals),false),
    'funnel',(SELECT jsonb_build_object('id',f.id,'first_goal_id',f.first_goal_id,
                                      'second_goal_id',f.second_goal_id,'enabled_at',f.enabled_at)
              FROM analytics_funnel f
              WHERE (f.tenant_root_id,f.business_id,f.client_id)=(site.tenant_root_id,site.business_id,site.id)
                AND f.archived_at IS NULL)
)
FROM site`

func (h *Handler) goals(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	var report goalSettings
	err := h.Svc.DB.WithPrincipal(r.Context(), principal, func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), goalSettingsQuery, business, site).Scan(&report)
	})
	if err != nil {
		httpx.WriteError(w, r, mapErr(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}

func validGoalName(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 80 &&
		strings.IndexFunc(s, unicode.IsControl) == -1
}

func (h *Handler) createGoal(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	var input struct {
		Name    string `json:"name"`
		Kind    string `json:"kind"`
		Matcher string `json:"matcher"`
	}
	if !httpx.DecodeJSONLimit(w, r, &input, 4<<10) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	input.Matcher = strings.TrimSpace(input.Matcher)
	var validMatcher bool
	switch input.Kind {
	case "event":
		validMatcher = input.Matcher != "" && NormalizeEventName(input.Matcher) == input.Matcher
	case "pageview":
		validMatcher = validReportPath(input.Matcher)
	}
	if !validGoalName(input.Name) || !validMatcher {
		httpx.WriteError(w, r, errs.ErrValidation)
		return
	}
	h.saveGoal(w, r, principal, http.StatusCreated,
		"SELECT "+goalFields+" FROM analytics_create_goal($1,$2,$3,$4,$5)", business, site, input.Name, input.Kind, input.Matcher)
}

func (h *Handler) editGoal(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(chi.URLParam(r, "goalID"))
	if err != nil {
		httpx.WriteError(w, r, errs.ErrNotFound)
		return
	}
	var input struct {
		Name    *string `json:"name"`
		Archive bool    `json:"archive"`
	}
	if !httpx.DecodeJSONLimit(w, r, &input, 4<<10) {
		return
	}
	if input.Name != nil {
		name := strings.TrimSpace(*input.Name)
		if !validGoalName(name) {
			httpx.WriteError(w, r, errs.ErrValidation)
			return
		}
		input.Name = &name
	} else if !input.Archive {
		httpx.WriteError(w, r, errs.ErrValidation)
		return
	}
	h.saveGoal(w, r, principal, http.StatusOK,
		"SELECT "+goalFields+" FROM analytics_edit_goal($1,$2,$3,$4,$5)", business, site, id, input.Name, input.Archive)
}

func (h *Handler) saveGoal(w http.ResponseWriter, r *http.Request, principal uuid.UUID, status int, query string, args ...any) {
	var result goal
	err := h.Svc.DB.WithPrincipal(r.Context(), principal, func(tx pgx.Tx) error {
		return tx.QueryRow(r.Context(), query, args...).Scan(
			&result.ID, &result.Name, &result.Kind, &result.Matcher, &result.EnabledAt, &result.ArchivedAt)
	})
	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23514" && pgErr.Message == "active goal limit reached" {
			httpx.WriteJSON(w, http.StatusConflict, map[string]string{"error": "active_goal_limit"})
		} else {
			httpx.WriteError(w, r, mapErr(err))
		}
		return
	}
	httpx.WriteJSON(w, status, result)
}

func (h *Handler) setFunnel(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	var input struct {
		First  json.RawMessage `json:"first_goal_id"`
		Second json.RawMessage `json:"second_goal_id"`
	}
	if !httpx.DecodeJSONLimit(w, r, &input, 4<<10) {
		return
	}
	var first, second *uuid.UUID
	if json.Unmarshal(input.First, &first) != nil || json.Unmarshal(input.Second, &second) != nil {
		httpx.WriteError(w, r, errs.ErrValidation)
		return
	}
	err := h.Svc.DB.WithPrincipal(r.Context(), principal, func(tx pgx.Tx) error {
		var status string
		if err := tx.QueryRow(r.Context(), "SELECT analytics_set_funnel($1,$2,$3,$4)", business, site, first, second).
			Scan(&status); err != nil {
			return err
		}
		switch status {
		case "saved":
			return nil
		case "invalid":
			return errs.ErrValidation
		default:
			return errs.ErrNotFound
		}
	})
	if err != nil {
		httpx.WriteError(w, r, mapErr(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type conversionCounts struct {
	Visits      int64    `json:"visits"`
	StepOne     int64    `json:"step_one"`
	Converted   int64    `json:"converted"`
	GoalEvents  int64    `json:"goal_events"`
	Unmatched   int64    `json:"unmatched_events"`
	Rate        *float64 `json:"rate"`
	StepOneRate *float64 `json:"step_one_rate"`
	StepTwoRate *float64 `json:"step_two_rate"`
}

type conversionBreakdown struct {
	conversionCounts
	Value string `json:"value"`
}

type conversionDay struct {
	conversionCounts
	Date string `json:"date"`
}

type conversionReport struct {
	conversionCounts
	From          string                `json:"from"`
	To            string                `json:"to"`
	CoverageFrom  string                `json:"coverage_from"`
	EligibleSince time.Time             `json:"eligible_since"`
	ArchivedAt    *time.Time            `json:"archived_at"`
	DataAsOf      *time.Time            `json:"data_as_of"`
	Series        []conversionDay       `json:"series"`
	LandingPages  []conversionBreakdown `json:"landing_pages"`
	Channels      []conversionBreakdown `json:"channels"`
	Comparison    conversionComparison  `json:"comparison"`
}

type conversionComparison struct {
	conversionCounts
	From     string `json:"from"`
	To       string `json:"to"`
	Complete bool   `json:"complete"`
}

const conversionQuery = `
WITH site AS (` + reportSite + `), meta AS (` + segmentMeta + `),
definition AS (
    SELECT g.id,g.enabled_at,g.archived_at
    FROM analytics_goal g JOIN site s
      ON (g.tenant_root_id,g.business_id,g.client_id)=(s.tenant_root_id,s.business_id,s.id)
    WHERE NOT $10::boolean AND g.id=$11::uuid
    UNION ALL
    SELECT f.id,f.enabled_at,f.archived_at
    FROM analytics_funnel f JOIN site s
      ON (f.tenant_root_id,f.business_id,f.client_id)=(s.tenant_root_id,s.business_id,s.id)
    WHERE $10::boolean AND f.archived_at IS NULL
),
facts AS MATERIALIZED (
    SELECT a.bucket_date,a.landing_path,a.channel,a.visits,a.step_one,a.converted,a.goal_events,a.unmatched_events
    FROM analytics_conversion_daily a JOIN site s
      ON (a.tenant_root_id,a.business_id,a.client_id)=(s.tenant_root_id,s.business_id,s.id)
    JOIN definition d ON a.definition_id=d.id
    CROSS JOIN meta
    WHERE a.bucket_date BETWEEN greatest($3::date,meta.coverage)
                            AND least($4::date,((meta.data_as_of - interval '1 microsecond') AT TIME ZONE 'UTC')::date)
      AND meta.data_as_of IS NOT NULL
      AND ($5::text IS NULL OR a.country=$5)
      AND ($6::text='' OR a.channel=$6)
      AND ($7::text='' OR a.landing_path=$7)
      AND (($5 IS NULL AND $6='' AND $7='') OR a.landing_path<>'')
),
grouped AS (
    SELECT bucket_date AS date,landing_path,channel,
           sum(visits)::bigint AS visits,sum(step_one)::bigint AS step_one,
           sum(converted)::bigint AS converted,sum(goal_events)::bigint AS goal_events,
           sum(unmatched_events)::bigint AS unmatched_events
    FROM facts
    WHERE bucket_date >= $8::date
    GROUP BY GROUPING SETS ((),(bucket_date),(landing_path),(channel))
),
total AS (
    SELECT coalesce(visits,0) AS visits,coalesce(step_one,0) AS step_one,
           coalesce(converted,0) AS converted,coalesce(goal_events,0) AS goal_events,
           coalesce(unmatched_events,0) AS unmatched_events
    FROM grouped WHERE date IS NULL AND landing_path IS NULL AND channel IS NULL
),
landings AS (
    SELECT g.landing_path AS value,g.visits,g.step_one,g.converted,g.goal_events,g.unmatched_events
    FROM grouped g WHERE g.landing_path<>'' ORDER BY g.visits DESC,g.landing_path LIMIT $9
),
channels AS (
    SELECT g.channel AS value,g.visits,g.step_one,g.converted,g.goal_events,g.unmatched_events
    FROM grouped g WHERE g.channel<>'' ORDER BY g.visits DESC,g.channel
),
prior AS (
    SELECT coalesce(sum(visits),0) AS visits,coalesce(sum(step_one),0) AS step_one,
           coalesce(sum(converted),0) AS converted,coalesce(sum(goal_events),0) AS goal_events,
           coalesce(sum(unmatched_events),0) AS unmatched_events
    FROM facts WHERE bucket_date < $8::date
)
SELECT to_jsonb(total) || jsonb_build_object(
    'from',$8::date,'to',$4::date,'coverage_from',meta.coverage,
    'eligible_since',greatest(d.enabled_at,meta.coverage::timestamp AT TIME ZONE 'UTC'),
    'archived_at',d.archived_at,'data_as_of',meta.data_as_of,
    'landing_pages',coalesce((SELECT jsonb_agg(to_jsonb(l) ORDER BY visits DESC,value) FROM landings l),'[]'::jsonb),
    'channels',coalesce((SELECT jsonb_agg(to_jsonb(c) ORDER BY visits DESC,value) FROM channels c),'[]'::jsonb),
    'series',coalesce((SELECT jsonb_agg(jsonb_build_object('date',days.day::date,
        'visits',coalesce(g.visits,0),'step_one',coalesce(g.step_one,0),
        'converted',coalesce(g.converted,0),'goal_events',coalesce(g.goal_events,0),
        'unmatched_events',coalesce(g.unmatched_events,0)) ORDER BY days.day)
        FROM generate_series(greatest($8::date,meta.coverage,(d.enabled_at AT TIME ZONE 'UTC')::date)::timestamp,
           least($4::date,((meta.data_as_of - interval '1 microsecond') AT TIME ZONE 'UTC')::date,
             ((coalesce(d.archived_at,'infinity') - interval '1 microsecond') AT TIME ZONE 'UTC')::date)::timestamp,
           interval '1 day') days(day)
        LEFT JOIN grouped g ON g.date=days.day::date
        WHERE meta.data_as_of IS NOT NULL AND meta.data_as_of >= d.enabled_at),'[]'::jsonb),
    'comparison',to_jsonb(prior) || jsonb_build_object('from',$3::date,'to',$8::date-1,'complete',
        coalesce(meta.coverage <= $3::date
           AND d.enabled_at <= $3::date::timestamp AT TIME ZONE 'UTC'
           AND (d.archived_at IS NULL OR d.archived_at >= $8::date::timestamp AT TIME ZONE 'UTC')
           AND meta.data_as_of >= $8::date::timestamp AT TIME ZONE 'UTC',false))
)
FROM definition d CROSS JOIN meta CROSS JOIN total CROSS JOIN prior
`

func (c *conversionCounts) rates(ordered bool) {
	c.Rate = conversionRate(c.Converted, c.Visits)
	if ordered {
		c.StepOneRate = conversionRate(c.StepOne, c.Visits)
		c.StepTwoRate = conversionRate(c.Converted, c.StepOne)
	}
}

func conversionRate(count, denominator int64) *float64 {
	if denominator == 0 {
		return nil
	}
	value := percent(count, denominator)
	return &value
}

func (h *Handler) conversions(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	f, valid := filtersFromRequest(r)
	from, to, validRange := reportRange(r)
	query := r.URL.Query()
	ordered := query.Get("funnel") == "true"
	id, parseErr := uuid.Parse(query.Get("goal_id"))
	if !valid || !validRange || (ordered && query.Get("goal_id") != "") ||
		(query.Get("funnel") != "" && !ordered) || (!ordered && query.Get("goal_id") == "") {
		httpx.WriteError(w, r, errs.ErrValidation)
		return
	}
	if !ordered && parseErr != nil {
		httpx.WriteError(w, r, errs.ErrNotFound)
		return
	}
	prevFrom := from.AddDate(0, 0, -int(to.Sub(from)/(24*time.Hour))-1)
	var report conversionReport
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	err := h.Svc.DB.WithPrincipal(ctx, principal, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, conversionQuery, business, site, prevFrom, to, f.country, f.channel, f.landing,
			from, topN, ordered, id).Scan(&report)
	})
	if err != nil {
		httpx.WriteError(w, r, mapErr(err))
		return
	}
	report.rates(ordered)
	report.Comparison.rates(ordered)
	for i := range report.Series {
		report.Series[i].rates(ordered)
	}
	for i := range report.LandingPages {
		report.LandingPages[i].rates(ordered)
	}
	for i := range report.Channels {
		report.Channels[i].rates(ordered)
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}
