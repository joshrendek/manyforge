package analytics

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/manyforge/manyforge/internal/platform/errs"
	"github.com/manyforge/manyforge/internal/platform/httpx"
)

type searchSettingsInput struct {
	BrandTerms     []string `json:"brand_terms"`
	MinImpressions int      `json:"min_impressions"`
}

func (h *Handler) searchEdit(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	var input searchSettingsInput
	if !httpx.DecodeJSONLimit(w, r, &input, 8<<10) {
		return
	}
	terms, valid := searchBrandTerms(input.BrandTerms)
	if !valid || input.MinImpressions < 1 || input.MinImpressions > 1_000_000 {
		httpx.WriteError(w, r, errs.ErrValidation)
		return
	}
	err := h.Svc.DB.WithPrincipal(r.Context(), principal, func(tx pgx.Tx) error {
		return searchMutation(r.Context(), tx, "SELECT analytics_search_edit($1,$2,$3,$4)",
			business, site, terms, input.MinImpressions)
	})
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func searchBrandTerms(raw []string) ([]string, bool) {
	result := make([]string, 0, len(raw))
	if len(raw) > 20 {
		return nil, false
	}
	seen := make(map[string]bool, len(raw))
	for _, term := range raw {
		if len(term) > 80 || strings.IndexFunc(term, unicode.IsControl) >= 0 {
			return nil, false
		}
		normalized := searchTerm(term)
		if normalized == "" || len(normalized) > 80 {
			return nil, false
		}
		if !seen[normalized] {
			seen[normalized] = true
			result = append(result, normalized)
		}
	}
	return result, true
}

func (h *Handler) searchReport(w http.ResponseWriter, r *http.Request) {
	principal, business, site, ok := propertyRuleRouteIDs(w, r)
	if !ok {
		return
	}
	_, _, validDays := reportRange(r)
	filters, validFilters := filtersFromRequest(r)
	brand := r.URL.Query().Get("brand")
	if brand == "" {
		brand = "all"
	}
	if !validDays || !validFilters || (brand != "all" && brand != "brand" && brand != "non_brand") {
		httpx.WriteError(w, r, errs.ErrValidation)
		return
	}
	days := defaultRangeDays
	if value := r.URL.Query().Get("days"); value != "" {
		days, _ = strconv.Atoi(value)
	}
	var goal *uuid.UUID
	if value := r.URL.Query().Get("goal_id"); value != "" {
		id, err := uuid.Parse(value)
		if err != nil {
			httpx.WriteError(w, r, errs.ErrNotFound)
			return
		}
		goal = &id
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()

	var report []byte
	err := h.Svc.DB.WithPrincipal(ctx, principal, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, searchReportSQL, business, site, days, filters.country, filters.landing, goal, brand, h.Search != nil).Scan(&report)
	})
	if err != nil {
		writeSearchError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(report)
}

const searchReportSQL = `WITH site AS MATERIALIZED (` + reportSite + ` AND status='active' AND revoked_at IS NULL),
connection AS MATERIALIZED (
    SELECT c.tenant_root_id,c.business_id,c.client_id,c.property,c.status,c.last_synced_at,
           c.finalized_through,c.brand_terms,c.min_impressions
    FROM analytics_search_connection c JOIN site s
      ON (c.tenant_root_id,c.business_id,c.client_id)=(s.tenant_root_id,s.business_id,s.id)
), goal AS MATERIALIZED (
    SELECT g.id,g.enabled_at,g.archived_at
    FROM analytics_goal g JOIN site s ON (g.tenant_root_id,g.business_id,g.client_id)=(s.tenant_root_id,s.business_id,s.id)
    WHERE g.id=$6
    UNION ALL
    SELECT f.id,f.enabled_at,f.archived_at
    FROM analytics_funnel f JOIN site s ON (f.tenant_root_id,f.business_id,f.client_id)=(s.tenant_root_id,s.business_id,s.id)
    WHERE f.id=$6
), period AS MATERIALIZED (
    SELECT least(coalesce((SELECT finalized_through FROM connection),(now() AT TIME ZONE 'America/Los_Angeles')::date-1),
                 (now() AT TIME ZONE 'America/Los_Angeles')::date-1) AS last
), coverage AS MATERIALIZED (
    SELECT p.last-$3::int+1 AS first,p.last,count(d.day) AS imported_days,
           count(d.day) FILTER (WHERE d.traffic_covered) AS traffic_days,
           count(d.day) FILTER (WHERE d.traffic_covered AND EXISTS (
               SELECT 1 FROM goal g WHERE (d.day+1)::timestamp AT TIME ZONE 'America/Los_Angeles'>g.enabled_at
                 AND (d.day::timestamp AT TIME ZONE 'America/Los_Angeles')<coalesce(g.archived_at,'infinity')
           )) AS conversion_days,
           count(d.day) FILTER (WHERE d.page_capped OR d.query_capped) AS capped_days,
           coalesce(sum(d.unmapped_visits),0)::bigint AS unmapped_visits
    FROM period p
    LEFT JOIN (analytics_search_day d JOIN connection c
      ON (d.tenant_root_id,d.business_id,d.client_id)=(c.tenant_root_id,c.business_id,c.client_id))
      ON d.day BETWEEN p.last-$3::int+1 AND p.last
    GROUP BY p.last
), rows AS MATERIALIZED (
    SELECT r.kind,r.origin,r.path,r.country,r.query,r.clicks,r.impressions,r.position_weight,r.visits,r.conversions
    FROM analytics_search_row r JOIN connection c
      ON (r.tenant_root_id,r.business_id,r.client_id)=(c.tenant_root_id,c.business_id,c.client_id)
    CROSS JOIN coverage d
    WHERE r.day BETWEEN d.first AND d.last
      AND ($4::text IS NULL OR r.country=$4) AND ($5::text='' OR r.path=$5)
      AND (r.kind<>'conversion' OR r.goal_id=$6)
), page_counts AS MATERIALIZED (
    SELECT origin,path,country,sum(clicks)::bigint AS clicks,sum(impressions)::bigint AS impressions,
           sum(position_weight)/nullif(sum(impressions),0) AS position,
           CASE WHEN (SELECT traffic_days FROM coverage)>0 THEN sum(visits)::bigint END AS visits,
           CASE WHEN (SELECT conversion_days FROM coverage)>0 THEN sum(conversions)::bigint END AS conversions
    FROM rows WHERE kind<>'query'
    GROUP BY GROUPING SETS ((origin,path,country),(country))
), classified AS MATERIALIZED (
    SELECT r.query,r.clicks,r.impressions,r.position_weight,
           CASE WHEN cardinality(c.brand_terms)=0 THEN 'unclassified'
                WHEN EXISTS (SELECT 1 FROM unnest(c.brand_terms) AS t(term) WHERE strpos(r.query,t.term)>0)
                THEN 'brand' ELSE 'non_brand' END AS brand
    FROM rows r CROSS JOIN connection c WHERE r.kind='query'
), opportunities AS (
    SELECT query,brand,sum(clicks)::bigint AS clicks,sum(impressions)::bigint AS impressions,
           sum(position_weight)/nullif(sum(impressions),0) AS position
    FROM classified WHERE ($7='all' OR brand=$7)
    GROUP BY query,brand
    HAVING sum(impressions)>=(SELECT min_impressions FROM connection)
        AND sum(position_weight)/nullif(sum(impressions),0) BETWEEN 4 AND 20
    ORDER BY impressions DESC,query LIMIT 50
)
SELECT jsonb_build_object(
    'enabled',$8::boolean,
    'property',c.property,'status',coalesce(c.status,'disconnected'),
    'brand_terms',coalesce(c.brand_terms,'{}'::text[]),'min_impressions',coalesce(c.min_impressions,100),
    'last_synced_at',c.last_synced_at,'finalized_through',c.finalized_through,
    'coverage',to_jsonb(d),
    'pages',coalesce((SELECT jsonb_agg(to_jsonb(p) ORDER BY p.impressions DESC,p.origin,p.path,p.country)
        FROM (SELECT * FROM page_counts WHERE origin IS NOT NULL
              ORDER BY impressions DESC,origin,path,country LIMIT 50) p),'[]'::jsonb),
    'countries',coalesce((SELECT jsonb_agg(to_jsonb(p)-'origin'-'path' ORDER BY p.impressions DESC,p.country)
        FROM (SELECT * FROM page_counts WHERE origin IS NULL ORDER BY impressions DESC,country LIMIT 250) p),'[]'::jsonb),
    'query_brands',coalesce((SELECT jsonb_agg(to_jsonb(b) ORDER BY b.brand)
        FROM (SELECT brand,sum(clicks)::bigint AS clicks,sum(impressions)::bigint AS impressions
              FROM classified GROUP BY brand) b),'[]'::jsonb),
    'opportunities',coalesce((SELECT jsonb_agg(to_jsonb(o) ORDER BY o.impressions DESC,o.query) FROM opportunities o),'[]'::jsonb)
)
FROM site LEFT JOIN connection c ON true CROSS JOIN coverage d
WHERE ($6::uuid IS NULL OR EXISTS (SELECT 1 FROM goal))`
