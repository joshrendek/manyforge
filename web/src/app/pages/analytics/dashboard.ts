import { Component, DestroyRef, OnInit, computed, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { combineLatest, Subscription } from 'rxjs';
import { FormsModule } from '@angular/forms';
import { ActivatedRoute, ParamMap, Router, RouterLink } from '@angular/router';
import { AnalyticsFilters, AnalyticsService, AnalyticsSummary, DayPoint } from '../../core/analytics.service';
import { EmptyState } from '../../ui/empty-state/empty-state';
import { PageHeader } from '../../ui/page-header/page-header';
import { Spinner } from '../../ui/spinner/spinner';
import { StatTile, StatTiles } from '../../ui/stat-tiles/stat-tiles';
import { AcquisitionPanel, channelLabels } from './acquisition';
import { ConversionsPanel } from './conversions';
import { PagesByCountryPanel } from './pages-by-country';
import { SearchConsolePanel } from './search-console';

// Analytics dashboard for one site.
//
// The chart is hand-rolled SVG rather than a charting dependency: it shows one selectable daily
// series at a time, and a chart library would be a much larger addition to the bundle.
@Component({
  selector: 'app-analytics-dashboard',
  imports: [FormsModule, RouterLink, PageHeader, EmptyState, Spinner, StatTiles, AcquisitionPanel, ConversionsPanel, PagesByCountryPanel, SearchConsolePanel],
  template: `
    <div class="mf-card" data-testid="analytics-dashboard-page">
      <mf-page-header title="Analytics" subtitle="Privacy-first, cookieless traffic">
        @if (loading()) {
          <span class="mf-loading-row" data-testid="analytics-loading" actions><mf-spinner /></span>
        }
      </mf-page-header>

      <div class="mf-filters">
        <div class="mf-field" style="flex:0 0 160px">
          <label for="an-range">Range</label>
          <select
            id="an-range"
            class="mf-select"
            data-testid="range-select"
            [ngModel]="days()"
            (ngModelChange)="setDays($event)"
            name="days"
          >
            <option [value]="7">Last 7 days</option>
            <option [value]="30">Last 30 days</option>
            <option [value]="90">Last 90 days</option>
          </select>
        </div>
        @if (summary() && businessId() && siteId()) {
          <div class="mf-field" style="align-self:flex-end">
            <a class="mf-btn mf-btn-sm" [routerLink]="['/analytics/sites', businessId(), siteId()]">
              Manage site
            </a>
          </div>
        }
        <div class="mf-field" style="align-self:flex-end">
          <a class="mf-btn mf-btn-sm" [routerLink]="['/analytics']" data-testid="back-to-sites">
            All sites
          </a>
        </div>
      </div>

      <form class="mf-filters" aria-label="Analytics filters" (ngSubmit)="applyFilters()">
        <div class="mf-field">
          <label for="an-country">Entry country code</label>
          <input id="an-country" class="mf-input" name="country" placeholder="US or unknown"
            pattern="[A-Za-z]{2}|unknown" [ngModel]="draftCountry()" (ngModelChange)="draftCountry.set($event)" />
        </div>
        <div class="mf-field">
          <label for="an-channel">Channel</label>
          <select id="an-channel" class="mf-select" name="channel" [ngModel]="draftChannel()"
            (ngModelChange)="draftChannel.set($event)">
            <option value="">All channels</option>
            @for (option of channelOptions; track option[0]) {
              <option [value]="option[0]">{{ option[1] }}</option>
            }
          </select>
        </div>
        <div class="mf-field">
          <label for="an-landing">Landing page</label>
          <input id="an-landing" class="mf-input" name="landing" placeholder="/pricing" maxlength="512"
            [ngModel]="draftLanding()" (ngModelChange)="draftLanding.set($event)" />
        </div>
        <button class="mf-btn mf-btn-sm" type="submit">Apply filters</button>
        @if (filtered()) {
          <button class="mf-btn mf-btn-sm" type="button" (click)="setFilters({})">Clear filters</button>
        }
      </form>
      @if (filterError()) { <p class="mf-err" role="alert">{{ filterError() }}</p> }
      @if (filtered()) {
        <p class="mf-hint">Filters apply to attributable browser visits and their same-day events.</p>
      }

      @if (summary(); as s) {
        @if (loading() || error()) { <p class="mf-hint">Showing the last successful traffic summary.</p> }
        <p class="mf-range" data-testid="analytics-date-range">
          Daily data in UTC: {{ s.from }} – {{ s.to }}.
          @if (s.coverage_from && s.coverage_from > s.from) {
            Filtered coverage starts {{ s.coverage_from }}.
          }
          @if (s.comparison.complete === false) {
            The previous-period comparison needs more measured days.
          } @else {
            Compared with {{ s.comparison.from }} – {{ s.comparison.to }}.
          }
          @if (s.data_as_of) {
            Data current through <time [attr.datetime]="s.data_as_of">{{ s.data_as_of }}</time
            >.
          } @else {
            Data freshness is not available yet.
          }
        </p>
        <mf-stat-tiles [tiles]="summaryTiles(s)" data-testid="analytics-stats" />

        @if (s.pageviews > 0) {
          <div class="mf-chart-header">
            <h2 class="mf-chart-title">Daily traffic</h2>
            <div class="mf-chart-toggle" aria-label="Chart metric">
              <button
                type="button"
                class="mf-btn mf-btn-sm"
                data-testid="chart-pageviews"
                [attr.aria-pressed]="chartMetric() === 'pageviews'"
                (click)="chartMetric.set('pageviews')"
              >
                Pageviews
              </button>
              <button
                type="button"
                class="mf-btn mf-btn-sm"
                data-testid="chart-visitors"
                [attr.aria-pressed]="chartMetric() === 'visitors'"
                (click)="chartMetric.set('visitors')"
              >
                Visitors
              </button>
            </div>
          </div>
          <svg
            class="mf-chart"
            data-testid="analytics-chart"
            [attr.viewBox]="'0 0 ' + chartWidth() + ' 120'"
            preserveAspectRatio="none"
            role="img"
            [attr.aria-label]="chartLabel()"
          >
            @for (p of s.series; track p.date; let i = $index) {
              <rect
                class="mf-bar"
                [attr.x]="i * barStep()"
                [attr.y]="120 - barHeight(chartValue(p))"
                [attr.width]="Math.max(barStep() - 2, 1)"
                [attr.height]="barHeight(chartValue(p))"
              >
                <title>{{ p.date }}: {{ p.pageviews }} pageviews, {{ p.visitors }} visitors</title>
              </rect>
            }
          </svg>
          <div class="mf-chart-axis" aria-hidden="true">
            <span>{{ s.from }}</span
            ><span>{{ s.to }}</span>
          </div>
          <details class="mf-chart-data" data-testid="analytics-chart-data">
            <summary>View daily data</summary>
            <div class="mf-table" role="table" aria-label="Daily analytics data">
              <div class="mf-tr mf-th" role="row">
                <span role="columnheader">Date (UTC)</span>
                <span role="columnheader">Pageviews</span>
                <span role="columnheader">Visitors</span>
              </div>
              @for (p of s.series; track p.date) {
                <div class="mf-tr" role="row" data-testid="daily-data-row">
                  <span role="cell">{{ p.date }}</span>
                  <span role="cell">{{ p.pageviews }}</span>
                  <span role="cell">{{ p.visitors }}</span>
                </div>
              }
            </div>
          </details>
        }

        <div class="mf-two-col">
          <div>
            <h3 class="mf-subhead">Top pages</h3>
            <div class="mf-table" data-testid="top-pages" role="table" aria-label="Top pages">
              <div class="mf-tr mf-th" role="row">
                <span style="flex:3" role="columnheader">Page</span>
                <span style="flex:1" role="columnheader">Pageviews</span>
              </div>
              @for (p of s.top_pages; track p.path) {
                <div class="mf-tr" role="row" data-testid="top-page-row">
                  <span style="flex:3" class="mf-ellipsis" role="cell" [title]="p.path">{{
                    p.path
                  }}</span>
                  <span style="flex:1" role="cell">{{ p.pageviews }}</span>
                </div>
              }
              @if (!s.top_pages.length) {
                <mf-empty-state title="No pages yet"
                  >Waiting for the first pageview.</mf-empty-state
                >
              }
            </div>
          </div>
          <div>
            <h3 class="mf-subhead">Top referrers</h3>
            <div
              class="mf-table"
              data-testid="top-referrers"
              role="table"
              aria-label="Top referrers"
            >
              <div class="mf-tr mf-th" role="row">
                <span style="flex:3" role="columnheader">Referrer</span>
                <span style="flex:1" role="columnheader">Pageviews</span>
              </div>
              @for (r of s.top_referrers; track r.host) {
                <div class="mf-tr" role="row" data-testid="top-referrer-row">
                  <span style="flex:3" class="mf-ellipsis" role="cell" [title]="r.host">{{
                    r.host
                  }}</span>
                  <span style="flex:1" role="cell">{{ r.pageviews }}</span>
                </div>
              }
              @if (!s.top_referrers.length) {
                <mf-empty-state title="No referrers">
                  All traffic so far is direct.
                </mf-empty-state>
              }
            </div>
          </div>
        </div>

        @if (propertyPanels().length) {
          <div class="mf-property-section" data-testid="property-breakdowns">
            <h2 class="mf-chart-title">Event properties</h2>
            <div class="mf-two-col">
              @for (property of propertyPanels(); track property.rule_id) {
                <div>
                  <h3 class="mf-subhead" [id]="'property-label-' + property.rule_id">
                    {{ property.label }}
                  </h3>
                  <p class="mf-property-context">
                    {{ property.event_name }} · {{ property.property_key }}
                  </p>
                  <table
                    class="mf-table mf-property-table"
                    data-testid="property-breakdown"
                    [attr.aria-labelledby]="'property-label-' + property.rule_id"
                  >
                    <thead>
                      <tr>
                        <th scope="col">{{ property.label }}</th>
                        <th scope="col">Events</th>
                      </tr>
                    </thead>
                    <tbody>
                      @for (value of property.values; track value.value) {
                        <tr data-testid="property-breakdown-row">
                          <td>
                            <span class="mf-ellipsis" [title]="value.value">{{ value.value }}</span>
                          </td>
                          <td>{{ value.events }}</td>
                        </tr>
                      }
                    </tbody>
                  </table>
                </div>
              }
            </div>
          </div>
        }

        <div class="mf-two-col">
          @for (b of breakdownPanels(); track b.key) {
            <div>
              <h3 class="mf-subhead">{{ b.label }}</h3>
              <div
                class="mf-table"
                [attr.data-testid]="'breakdown-' + b.key"
                role="table"
                [attr.aria-label]="b.label"
              >
                <div class="mf-tr mf-th" role="row">
                  <span style="flex:3" role="columnheader">{{ b.label }}</span>
                  <span style="flex:1" role="columnheader">{{ b.metric }}</span>
                </div>
                @for (v of b.rows; track v.value) {
                  <div class="mf-tr" role="row" data-testid="breakdown-row">
                    <span style="flex:3" class="mf-ellipsis" role="cell" [title]="v.value">{{
                      v.value
                    }}</span>
                    <span style="flex:1" role="cell">{{ v.pageviews }}</span>
                  </div>
                }
              </div>
            </div>
          }
        </div>

        @if (s.pageviews === 0 && !loading()) {
          <mf-empty-state title="No traffic yet" data-testid="analytics-empty">
            Paste this site's embed tag into your HTML and reload the page. Data appears within a
            minute or two.
          </mf-empty-state>
        }
      }

      @if (businessId() && siteId()) {
        <mf-acquisition [businessId]="businessId()" [siteId]="siteId()" [days]="days()" [filters]="filters()" />
        <mf-pages-by-country [businessId]="businessId()" [siteId]="siteId()" [days]="days()"
          [filters]="filters()" (countrySelected)="selectCountry($event)" />
        <mf-conversions [businessId]="businessId()" [siteId]="siteId()" [days]="days()" [filters]="filters()" />
        <mf-search-console [businessId]="businessId()" [siteId]="siteId()" [days]="days()" [filters]="filters()" />
      }

      <div data-testid="country-status" role="status">
        @if (countryUnavailable()) {
          <p class="mf-hint" data-testid="country-unavailable">
            Country data is unavailable for this date range. It appears only when the deployment's
            trusted edge supplies a supported country for a request.
          </p>
        }
      </div>

      @if (error()) {
        <p class="mf-err" data-testid="analytics-error">{{ error() }}</p>
      }
    </div>
  `,
  styles: [
    `
      .mf-loading-row {
        display: flex;
        align-items: center;
        gap: 10px;
      }
      .mf-range,
      .mf-chart-axis,
      .mf-chart-data {
        font-size: var(--mf-fs-xs);
        color: var(--mf-text-muted);
      }
      .mf-range {
        margin: 12px 0 0;
      }
      .mf-chart-header,
      .mf-chart-axis {
        display: flex;
        align-items: center;
        justify-content: space-between;
        gap: 12px;
      }
      .mf-chart-title {
        font-size: var(--mf-fs-sm);
        margin: 0;
      }
      .mf-chart-toggle {
        display: flex;
        gap: 6px;
      }
      .mf-chart-toggle [aria-pressed='true'] {
        border-color: var(--mf-accent);
        color: var(--mf-accent);
      }
      .mf-chart {
        width: 100%;
        height: 120px;
        margin: 8px 0 4px;
        display: block;
      }
      .mf-bar {
        fill: var(--mf-accent);
      }
      .mf-chart-data {
        margin: 8px 0 20px;
      }
      .mf-chart-data summary {
        cursor: pointer;
      }
      .mf-chart-data .mf-table {
        margin-top: 8px;
        max-height: 260px;
        overflow: auto;
      }
      .mf-two-col {
        display: grid;
        grid-template-columns: repeat(auto-fit, minmax(260px, 1fr));
        gap: 24px;
      }
      .mf-subhead {
        font-size: var(--mf-fs-sm);
        color: var(--mf-text-muted);
        margin: 0 0 8px;
      }
      .mf-ellipsis {
        overflow: hidden;
        text-overflow: ellipsis;
        white-space: nowrap;
      }
      .mf-hint {
        font-size: var(--mf-fs-sm);
        color: var(--mf-text);
        margin-top: 16px;
      }
      .mf-property-section {
        margin-top: 24px;
      }
      .mf-property-context {
        margin: -4px 0 8px;
        color: var(--mf-text-muted);
        font-family: ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, monospace;
        font-size: var(--mf-fs-xs);
        overflow-wrap: anywhere;
      }
      .mf-property-table {
        width: 100%;
        border-spacing: 0;
        table-layout: fixed;
      }
      .mf-property-table th,
      .mf-property-table td {
        padding: 11px 14px;
        border-bottom: 1px solid var(--mf-border);
        text-align: left;
      }
      .mf-property-table th {
        background: var(--mf-surface-2);
        color: var(--mf-text-faint);
        font-size: var(--mf-fs-xs);
        font-weight: 600;
        letter-spacing: 0.04em;
        text-transform: uppercase;
      }
      .mf-property-table th:first-child,
      .mf-property-table td:first-child {
        width: 75%;
      }
      .mf-property-table tbody tr:last-child td {
        border-bottom: 0;
      }
      .mf-property-table .mf-ellipsis {
        display: block;
      }
    `,
  ],
})
export class AnalyticsDashboardComponent implements OnInit {
  private route = inject(ActivatedRoute);
  private router = inject(Router);
  private destroyRef = inject(DestroyRef);
  private summaryRequest?: Subscription;
  protected readonly channelOptions = Object.entries(channelLabels);
  private api = inject(AnalyticsService);

  // Exposed so the template can call Math.max in the bar width expression.
  protected readonly Math = Math;

  businessId = signal('');
  siteId = signal('');
  days = signal(30);
  filters = signal<AnalyticsFilters>({});
  draftCountry = signal('');
  draftChannel = signal('');
  draftLanding = signal('');
  filterError = signal('');
  filtered = computed(() => Object.values(this.filters()).some(Boolean));
  chartMetric = signal<'pageviews' | 'visitors'>('pageviews');
  summary = signal<AnalyticsSummary | null>(null);
  loading = signal(false);
  error = signal('');

  private maxChartValue = computed(() => {
    const s = this.summary();
    if (!s || !s.series.length) return 0;
    const metric = this.chartMetric();
    return s.series.reduce((max, point) => Math.max(max, point[metric]), 0);
  });

  chartWidth = computed(() => Math.max((this.summary()?.series.length ?? 0) * 12, 1));
  barStep = computed(() => 12);

  // Only dimensions that actually have data get a panel. Rendering six empty tables on a site
  // that has never used a UTM tag is noise, not information.
  breakdownPanels = computed(() => {
    const b = this.summary()?.breakdowns ?? {};
    const labels: Record<string, string> = {
      event: 'Events',
      country: 'Countries',
      device: 'Devices',
      browser: 'Browsers',
      utm_source: 'Campaign source',
      utm_medium: 'Campaign medium',
      utm_campaign: 'Campaign',
    };
    return Object.keys(labels)
      .filter((k) => (b[k]?.length ?? 0) > 0)
      .map((k) => ({
        key: k,
        label: labels[k],
        // The 'event' dimension counts CUSTOM EVENTS, not pageviews. The API reuses the
        // `pageviews` field across every dimension, so labelling the column generically would
        // report event counts under the wrong metric — a number that silently disagrees with the
        // pageview total above it.
        metric: k === 'event' ? 'Events' : 'Pageviews',
        rows: b[k],
      }));
  });

  // Active rules with no values remain useful in the management surface, but an empty dashboard
  // table is noise. Render only properties with aggregate data in the selected window.
  propertyPanels = computed(() =>
    (this.summary()?.property_breakdowns ?? []).filter((property) => property.values.length > 0),
  );

  // Traffic with no resolved countries can mean a historical range, absent/unsupported edge
  // values, or no trusted edge signal. Surface that neutral state rather than inferring which
  // deployment condition caused it.
  countryUnavailable = computed(() => {
    const s = this.summary();
    if (!s || s.pageviews === 0) return false;
    return (s.breakdowns?.['country']?.length ?? 0) === 0;
  });

  chartLabel = computed(() => {
    const s = this.summary();
    if (!s) return 'Pageviews chart';
    const label = this.chartMetric() === 'pageviews' ? 'Pageviews' : 'Daily visitors';
    return `${label} per day from ${s.from} to ${s.to}, peak ${this.maxChartValue()}`;
  });

  barHeight(v: number): number {
    const max = this.maxChartValue();
    if (max <= 0) return 0;
    return Math.max((v / max) * 110, v > 0 ? 2 : 0);
  }

  chartValue(point: DayPoint): number {
    return point[this.chartMetric()];
  }

  summaryTiles(summary: AnalyticsSummary): StatTile[] {
    return [
      {
        label: 'Pageviews',
        value: summary.pageviews.toLocaleString(),
        change: summary.comparison.complete === false ? undefined : this.percentChangeLabel(
          summary.comparison.pageviews_change_percent,
          summary.comparison.pageviews,
        ),
        testid: 'stat-pageviews',
      },
      {
        label: 'Average daily visitors',
        value: summary.average_daily_visitors.toFixed(1),
        change: summary.comparison.complete === false ? undefined : this.percentChangeLabel(
          summary.comparison.average_daily_visitors_change_percent,
          summary.comparison.average_daily_visitors,
          1,
        ),
        detail: `Peak day: ${summary.visitors.toLocaleString()}`,
        testid: 'stat-visitors',
      },
      {
        label: 'Direct traffic share',
        value: `${summary.direct_share.toFixed(1)}%`,
        change: summary.comparison.complete === false ? undefined : this.pointChangeLabel(
          summary.comparison.direct_share_change_percentage_points,
          summary.comparison.direct_share,
        ),
        detail: `${summary.direct_pageviews.toLocaleString()} pageviews`,
        testid: 'stat-direct',
      },
    ];
  }

  percentChangeLabel(change: number | null, previous: number, previousDigits = 0): string {
    if (change === null) return `No prior baseline (${previous.toFixed(previousDigits)} prior)`;
    const prefix = change > 0 ? '+' : '';
    return `${prefix}${change.toFixed(1)}% vs ${previous.toFixed(previousDigits)} prior`;
  }

  pointChangeLabel(change: number, previous: number): string {
    const prefix = change > 0 ? '+' : '';
    return `${prefix}${change.toFixed(1)} points vs ${previous.toFixed(1)}% prior`;
  }

  ngOnInit(): void {
    const render = (path: ParamMap, query?: ParamMap) => {
      const business = path.get('businessId') ?? '';
      const site = path.get('siteId') ?? '';
      if (this.businessId() !== business || this.siteId() !== site) {
        this.summary.set(null);
      }
      this.businessId.set(business);
      this.siteId.set(site);
      const current: AnalyticsFilters = {
        country: query?.get('country') ?? undefined,
        channel: query?.get('channel') ?? undefined,
        landing_path: query?.get('landing_path') ?? undefined,
      };
      this.filters.set(current);
      this.draftCountry.set(current.country ?? '');
      this.draftChannel.set(current.channel ?? '');
      this.draftLanding.set(current.landing_path ?? '');
      this.reload();
    };
    if (this.route.paramMap && this.route.queryParamMap) {
      combineLatest([this.route.paramMap, this.route.queryParamMap])
        .pipe(takeUntilDestroyed(this.destroyRef))
        .subscribe(([path, query]) => render(path, query));
    } else {
      render(this.route.snapshot.paramMap);
    }
  }

  applyFilters(): void {
    const country = this.draftCountry().trim();
    const path = this.draftLanding().trim();
    if (country && country !== 'unknown' && !/^[a-z]{2}$/i.test(country)) {
      this.filterError.set('Enter a two-letter country code or unknown.');
      return;
    }
    if (path && (!path.startsWith('/') || /[?#]/.test(path))) {
      this.filterError.set('Enter a path beginning with /.');
      return;
    }
    this.setFilters({
      country: country === 'unknown' ? country : country.toUpperCase(),
      channel: this.draftChannel(),
      landing_path: path === '/' ? path : path.replace(/\/+$/, ''),
    });
  }

  selectCountry(country: string): void {
    this.setFilters({ ...this.filters(), country: country || 'unknown' });
  }

  setFilters(filters: AnalyticsFilters): void {
    this.filterError.set('');
    void this.router.navigate([], {
      relativeTo: this.route,
      queryParamsHandling: 'merge',
      queryParams: {
        country: filters.country || null,
        channel: filters.channel || null,
        landing_path: filters.landing_path || null,
      },
    });
  }

  setDays(d: number | string): void {
    this.days.set(Number(d));
    this.reload();
  }

  reload(): void {
    const biz = this.businessId();
    const site = this.siteId();
    if (!biz || !site) return;
    this.loading.set(true);
    this.summaryRequest?.unsubscribe();
    this.summaryRequest = this.api.summary(biz, site, this.days(), this.filters())
      .pipe(takeUntilDestroyed(this.destroyRef)).subscribe({
      next: (s) => {
        this.summary.set(s);
        this.error.set('');
        this.loading.set(false);
      },
      error: () => {
        this.error.set('Could not load analytics');
        this.loading.set(false);
      },
    });
  }
}
