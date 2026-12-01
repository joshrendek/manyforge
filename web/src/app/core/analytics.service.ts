import { HttpClient } from '@angular/common/http';
import { Injectable, inject } from '@angular/core';
import { Observable } from 'rxjs';

// Web analytics (spec 011 / manyforge-as0) plus the telemetry-client registration it reports on
// (spec 010 / manyforge-p20). Shapes mirror the Go response DTOs (snake_case) exactly.

// A registered telemetry client. For analytics this is "a site".
//
// publishable_key is PUBLIC — it is designed to be pasted into a web page, so it is safe to
// display with a copy button, unlike a masked token.
export interface TelemetryClient {
  id: string;
  business_id: string;
  tenant_root_id: string;
  kind: 'analytics' | 'crash';
  name: string;
  publishable_key: string;
  // Exact browser origins accepted by web collection. Empty is an explicit legacy-unrestricted
  // state; Origin reduces accidental pollution but is spoofable and is not authentication.
  allowed_origins: string[];
  status: string;
  // Whether ingest DEMANDS an HMAC for this client. False is the embeddable mode.
  require_signature: boolean;
  // Whether a signing secret exists. The secret itself is never returned after creation.
  has_secret: boolean;
  // Write-once signing secret (`mfs_…`). Present ONLY in the create response; the API never
  // returns it again. The UI must show it exactly once and must not try to re-fetch it.
  secret?: string;
  created_at: string;
  revoked_at?: string | null;
  // Authenticated list responses include this for analytics clients. Mutation responses and
  // crash clients omit it because their health models differ.
  analytics_health?: AnalyticsSiteHealth;
}

export interface AnalyticsSiteHealth {
  status: 'checking' | 'never_seen' | 'healthy' | 'stale' | 'revoked';
  receiving_data: boolean;
  last_accepted_at: string | null;
  activity_data_as_of: string | null;
  data_as_of: string | null;
}

export interface TelemetryMoveTarget {
  id: string;
  tenant_root_id: string;
  name: string;
  is_tenant_root: boolean;
}

export interface DayPoint {
  date: string;
  pageviews: number;
  visitors: number;
}

export interface PathCount {
  path: string;
  pageviews: number;
  visitors: number;
}

export interface HostCount {
  host: string;
  pageviews: number;
  visitors: number;
}

export interface ValueCount {
  value: string;
  pageviews: number;
  visitors: number;
}

export interface AnalyticsPropertyValueCount {
  value: string;
  events: number;
  visitors: number;
}

export interface AnalyticsPropertyBreakdown {
  rule_id: string;
  event_name: string;
  property_key: string;
  label: string;
  values: AnalyticsPropertyValueCount[];
}

// One card on the multi-site overview grid.
//
// Average daily visitors is the headline. `visitors` remains the peak day as secondary context;
// neither field claims a cross-day deduplicated total, which the rotating-salt model cannot make.
export interface OverviewSite {
  client_id: string;
  name: string;
  business_id: string;
  business_name: string;
  pageviews: number;
  visitors: number;
  average_daily_visitors: number;
  series: DayPoint[];
}

export interface AnalyticsSummary {
  from: string;
  to: string;
  // Common completed watermark for every rollup feeding the dashboard; null until all complete.
  data_as_of: string | null;
  coverage_from?: string;
  pageviews: number;
  // PEAK DAILY unique visitors across the window — not a sum and not a cross-day total. The
  // visitor hash rotates daily by design, so no cross-day identifier exists to deduplicate with.
  visitors: number;
  // Mean of every daily visitor count in the selected range, including zero-traffic days.
  average_daily_visitors: number;
  direct_pageviews: number;
  // Percentage in the range 0..100.
  direct_share: number;
  comparison: AnalyticsSummaryComparison;
  series: DayPoint[];
  top_pages: PathCount[];
  top_referrers: HostCount[];
  // Keyed by dimension: event, utm_source, utm_medium, utm_campaign, device, browser, country.
  // A tracked dimension with no data is present but empty, so the UI can tell "nothing collected"
  // apart from "not a dimension we track".
  breakdowns: Record<string, ValueCount[]>;
  // Active governed properties. Values come from bounded daily rollups, never raw events.
  property_breakdowns: AnalyticsPropertyBreakdown[];
}

export interface AnalyticsSummaryComparison {
  complete?: boolean;
  from: string;
  to: string;
  pageviews: number;
  average_daily_visitors: number;
  direct_pageviews: number;
  direct_share: number;
  // Null means the prior value was zero, so a finite percentage change is undefined.
  pageviews_change_percent: number | null;
  average_daily_visitors_change_percent: number | null;
  direct_share_change_percentage_points: number;
}

export interface AnalyticsOverview {
  sites: OverviewSite[];
  data_as_of: string | null;
}

// One exact custom-event property the operator chooses to retain for reporting.
export interface AnalyticsPropertyRuleInput {
  event_name: string;
  property_key: string;
  label: string;
}

// A saved rule with a stable identity and non-retroactive activation boundary.
export interface AnalyticsPropertyRule extends AnalyticsPropertyRuleInput {
  id: string;
  enabled_at: string;
}

export interface AcquisitionCounts {
  visits: number;
  matched_visits: number;
}

export interface AcquisitionReport {
  from: string;
  to: string;
  timezone: string;
  coverage_from: string;
  data_as_of: string | null;
  visits: number;
  series: { date: string; visits: number }[];
  landing_count: number;
  landing_pages: (AcquisitionCounts & {
    path: string;
    referrer_count: number;
    referrers: (AcquisitionCounts & { host: string })[];
  })[];
  channels: (AcquisitionCounts & { channel: string; visitors: number })[];
  event_names: string[];
  event_name: string;
  matched_events: number;
  matched_visits: number;
  unmatched_events: number;
}

export interface BrowserSigningStatus {
  enabled: boolean;
  secret?: string;
}

export interface AnalyticsFilters {
  country?: string;
  channel?: string;
  landing_path?: string;
}

export interface AnalyticsGoalInput {
  name: string;
  kind: 'event' | 'pageview';
  matcher: string;
}

export interface AnalyticsGoal extends AnalyticsGoalInput {
  id: string;
  enabled_at: string;
  archived_at: string | null;
}

export interface AnalyticsGoalSettings {
  goals: AnalyticsGoal[];
  funnel: {
    id: string;
    first_goal_id: string;
    second_goal_id: string;
    enabled_at: string;
  } | null;
  more_goals: boolean;
}

export interface ConversionCounts {
  visits: number;
  step_one: number;
  converted: number;
  goal_events: number;
  unmatched_events: number;
  rate: number | null;
  step_one_rate: number | null;
  step_two_rate: number | null;
}

export interface ConversionReport extends ConversionCounts {
  from: string;
  to: string;
  coverage_from: string;
  eligible_since: string;
  archived_at: string | null;
  data_as_of: string | null;
  series: (ConversionCounts & { date: string })[];
  landing_pages: (ConversionCounts & { value: string })[];
  channels: (ConversionCounts & { value: string })[];
  comparison: ConversionCounts & { from: string; to: string; complete: boolean };
}

export interface PagesByCountryReport {
  measured: boolean;
  coverage_from: string;
  data_as_of: string | null;
  rows: { country: string; path: string; pageviews: number; visitors: number; share: number }[];
}

export type SearchBrand = 'all' | 'brand' | 'non_brand';

export interface SearchConsoleCounts {
  country: string;
  clicks: number;
  impressions: number;
  position: number | null;
  visits: number | null;
  conversions: number | null;
}

export interface SearchConsoleReport {
  enabled: boolean;
  property: string | null;
  status: 'disconnected' | 'active' | 'retry' | 'reauthorize';
  brand_terms: string[];
  min_impressions: number;
  last_synced_at: string | null;
  finalized_through: string | null;
  coverage: {
    first: string;
    last: string;
    imported_days: number;
    traffic_days: number;
    conversion_days: number;
    capped_days: number;
    unmapped_visits: number;
  };
  pages: (SearchConsoleCounts & { origin: string; path: string })[];
  countries: SearchConsoleCounts[];
  query_brands: { brand: 'brand' | 'non_brand' | 'unclassified'; clicks: number; impressions: number }[];
  opportunities: { query: string; brand: 'brand' | 'non_brand' | 'unclassified'; clicks: number; impressions: number; position: number }[];
}

function reportParams(days: number, filters: AnalyticsFilters): Record<string, string | number> {
  const params: Record<string, string | number> = { days };
  if (filters.country) params['country'] = filters.country;
  if (filters.channel) params['channel'] = filters.channel;
  if (filters.landing_path) params['landing_path'] = filters.landing_path;
  return params;
}

@Injectable({ providedIn: 'root' })
export class AnalyticsService {
  private http = inject(HttpClient);

  acquisition(
    businessId: string,
    siteId: string,
    days: number,
    eventName: string,
    filters: AnalyticsFilters = {},
  ): Observable<AcquisitionReport> {
    const params = reportParams(days, filters);
    if (eventName) params['event_name'] = eventName;
    return this.http.get<AcquisitionReport>(
      `/api/v1/businesses/${businessId}/analytics/sites/${siteId}/acquisition`,
      { params },
    );
  }

  pagesByCountry(business: string, site: string, days: number, filters: AnalyticsFilters) {
    return this.http.get<PagesByCountryReport>(this.siteURL(business, site, 'pages-by-country'), {
      params: reportParams(days, filters),
    });
  }

  goals(business: string, site: string) {
    return this.http.get<AnalyticsGoalSettings>(this.siteURL(business, site, 'goals'));
  }

  createGoal(business: string, site: string, goal: AnalyticsGoalInput) {
    return this.http.post<AnalyticsGoal>(this.siteURL(business, site, 'goals'), goal);
  }

  editGoal(business: string, site: string, goal: string, change: { name?: string; archive?: true }) {
    return this.http.patch<AnalyticsGoal>(this.siteURL(business, site, `goals/${goal}`), change);
  }

  setFunnel(business: string, site: string, first: string | null, second: string | null) {
    return this.http.put<void>(this.siteURL(business, site, 'funnel'), {
      first_goal_id: first,
      second_goal_id: second,
    });
  }

  conversions(
    business: string,
    site: string,
    days: number,
    filters: AnalyticsFilters,
    selection: string,
  ) {
    const params = reportParams(days, filters);
    if (selection === 'funnel') params['funnel'] = 'true';
    else params['goal_id'] = selection;
    return this.http.get<ConversionReport>(this.siteURL(business, site, 'conversions'), { params });
  }

  searchConsoleReport(
    business: string, site: string, days: number, filters: AnalyticsFilters, goal: string, brand: SearchBrand,
  ) {
    const params = reportParams(days, { country: filters.country, landing_path: filters.landing_path });
    if (goal) params['goal_id'] = goal;
    if (brand !== 'all') params['brand'] = brand;
    return this.http.get<SearchConsoleReport>(this.siteURL(business, site, 'search-console'), { params });
  }

  authorizeSearchConsole(business: string, site: string) {
    return this.http.post<{ authorization_url: string }>(this.siteURL(business, site, 'search-console/authorize'), {});
  }

  completeSearchConsole(state: string, code: string) {
    return this.http.post<{ business_id: string; site_id: string }>(
      '/api/v1/analytics/search-console/complete', { state, code },
    );
  }

  searchConsoleProperties(business: string, site: string) {
    return this.http.get<{ properties: { property: string }[] }>(
      this.siteURL(business, site, 'search-console/properties'),
    );
  }

  selectSearchConsoleProperty(business: string, site: string, property: string) {
    return this.http.put<void>(this.siteURL(business, site, 'search-console/property'), { property });
  }

  editSearchConsole(business: string, site: string, brand_terms: string[], min_impressions: number) {
    return this.http.patch<void>(this.siteURL(business, site, 'search-console'), { brand_terms, min_impressions });
  }

  disconnectSearchConsole(business: string, site: string) {
    return this.http.delete<void>(this.siteURL(business, site, 'search-console'));
  }

  private siteURL(business: string, site: string, path: string): string {
    return `/api/v1/businesses/${business}/analytics/sites/${site}/${path}`;
  }

  browserSigningStatus(businessId: string, siteId: string): Observable<BrowserSigningStatus> {
    return this.http.get<BrowserSigningStatus>(this.browserSigningURL(businessId, siteId));
  }

  setBrowserSigning(
    businessId: string,
    siteId: string,
    enable: boolean,
  ): Observable<BrowserSigningStatus> {
    const url = this.browserSigningURL(businessId, siteId);
    return enable
      ? this.http.post<BrowserSigningStatus>(url, {})
      : this.http.delete<BrowserSigningStatus>(url);
  }

  private browserSigningURL(businessId: string, siteId: string): string {
    return `/api/v1/businesses/${businessId}/analytics/sites/${siteId}/signing-secret`;
  }

  listClients(businessId: string): Observable<{ clients: TelemetryClient[] }> {
    return this.http.get<{ clients: TelemetryClient[] }>(
      `/api/v1/businesses/${businessId}/telemetry/clients`,
    );
  }

  createClient(
    businessId: string,
    body: {
      kind: 'analytics' | 'crash';
      name: string;
      require_signature: boolean;
      allowed_origins?: string[];
    },
  ): Observable<TelemetryClient> {
    return this.http.post<TelemetryClient>(
      `/api/v1/businesses/${businessId}/telemetry/clients`,
      body,
    );
  }

  setAllowedOrigins(
    businessId: string,
    clientId: string,
    allowedOrigins: string[],
  ): Observable<TelemetryClient> {
    return this.http.put<TelemetryClient>(
      `/api/v1/businesses/${businessId}/telemetry/clients/${clientId}/allowed-origins`,
      { allowed_origins: allowedOrigins },
    );
  }

  // Returns the complete governed property set for an active analytics site.
  propertyRules(
    businessId: string,
    clientId: string,
  ): Observable<{ rules: AnalyticsPropertyRule[] }> {
    return this.http.get<{ rules: AnalyticsPropertyRule[] }>(
      `/api/v1/businesses/${businessId}/analytics/sites/${clientId}/property-rules`,
    );
  }

  // Atomically replaces the complete set; an empty array explicitly clears retention.
  replacePropertyRules(
    businessId: string,
    clientId: string,
    rules: AnalyticsPropertyRuleInput[],
  ): Observable<{ rules: AnalyticsPropertyRule[] }> {
    return this.http.put<{ rules: AnalyticsPropertyRule[] }>(
      `/api/v1/businesses/${businessId}/analytics/sites/${clientId}/property-rules`,
      { rules },
    );
  }

  revokeClient(businessId: string, clientId: string): Observable<TelemetryClient> {
    return this.http.post<TelemetryClient>(
      `/api/v1/businesses/${businessId}/telemetry/clients/${clientId}/revoke`,
      {},
    );
  }

  moveTargets(
    businessId: string,
    clientId: string,
  ): Observable<{ targets: TelemetryMoveTarget[] }> {
    return this.http.get<{ targets: TelemetryMoveTarget[] }>(
      `/api/v1/businesses/${businessId}/telemetry/clients/${clientId}/move-targets`,
    );
  }

  moveClient(
    sourceBusinessId: string,
    clientId: string,
    targetBusinessId: string,
  ): Observable<TelemetryClient> {
    return this.http.post<TelemetryClient>(
      `/api/v1/businesses/${sourceBusinessId}/telemetry/clients/${clientId}/move`,
      { target_business_id: targetBusinessId },
    );
  }

  // Every site the caller can read, across every business. No business id: the server decides
  // which businesses qualify, from the caller's permissions.
  overview(days: number): Observable<AnalyticsOverview> {
    return this.http.get<AnalyticsOverview>(`/api/v1/analytics/overview?days=${days}`);
  }

  summary(
    businessId: string,
    clientId: string,
    days: number,
    filters: AnalyticsFilters = {},
  ): Observable<AnalyticsSummary> {
    return this.http.get<AnalyticsSummary>(
      `/api/v1/businesses/${businessId}/analytics/summary`,
      { params: { client_id: clientId, ...reportParams(days, filters) } },
    );
  }

  // The embed tag a tenant pastes into their site. Built from the browser's own origin so it is
  // correct in dev, on a preview host, and in production without configuration.
  embedSnippet(publishableKey: string): string {
    const origin = typeof location !== 'undefined' ? location.origin : '';
    return `<script defer src="${origin}/a.js" data-key="${publishableKey}"></script>`;
  }
}
