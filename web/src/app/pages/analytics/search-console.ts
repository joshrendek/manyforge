import { DecimalPipe } from '@angular/common';
import { Component, DestroyRef, computed, inject, input, signal } from '@angular/core';
import { takeUntilDestroyed, toObservable } from '@angular/core/rxjs-interop';
import { FormsModule } from '@angular/forms';
import { ActivatedRoute, Router } from '@angular/router';
import { EMPTY, Observable, catchError, switchMap, tap } from 'rxjs';
import {
  AnalyticsFilters,
  AnalyticsGoalSettings,
  AnalyticsService,
  SearchBrand,
  SearchConsoleReport,
} from '../../core/analytics.service';

@Component({
  selector: 'mf-search-console',
  imports: [DecimalPipe, FormsModule],
  template: `
    <details class="search-console" [open]="opened()" (toggle)="toggle($event)">
      <summary>Google Search Console</summary>
      @if (loading()) {
        <p role="status">Loading Search Console…</p>
      }
      @if (error()) {
        <p role="alert" class="mf-err">{{ error() }}</p>
        <button class="mf-btn mf-btn-sm" type="button" (click)="refresh()">Reload report</button>
      }
      @if (choosing()) {
        <form class="mf-filters" aria-label="Select Search Console property" (ngSubmit)="connect()">
          <div class="mf-field">
            <label for="search-property">Google property</label>
            <select
              id="search-property"
              name="property"
              class="mf-select"
              [ngModel]="property()"
              (ngModelChange)="property.set($event)"
            >
              <option value="">Select a property</option>
              @for (value of properties(); track value) {
                <option [value]="value">{{ value }}</option>
              }
            </select>
          </div>
          <button class="mf-btn mf-btn-sm" type="submit" [disabled]="busy() || !property()">
            Connect property
          </button>
        </form>
        @if (!properties().length && !busy()) {
          <p>No readable Search Console properties were found.</p>
        }
      }
      @if (report(); as report) {
        @if (!report.enabled) {
          <p class="mf-hint">Google Search Console is unavailable on this instance.</p>
        } @else if (!choosing() && !report.property) {
          <p>
            Connect a Google property to see search impressions, clicks, visits and conversions.
          </p>
          <button class="mf-btn mf-btn-sm" type="button" [disabled]="busy()" (click)="authorize()">
            Connect Google
          </button>
        }
        @if (report.property) {
          <div class="connection">
            <strong>{{ report.property }}</strong>
            @switch (report.status) {
              @case ('retry') {
                <span>Import delayed. ManyForge will retry.</span>
              }
              @case ('reauthorize') {
                <span>Google access expired. Reconnect to resume importing.</span>
              }
              @default {
                @if (!report.coverage.imported_days) {
                  <span>Waiting for finalized Google data.</span>
                }
              }
            }
            @if (report.enabled && !choosing()) {
              <button
                class="mf-btn mf-btn-sm"
                type="button"
                [disabled]="busy()"
                (click)="authorize()"
              >
                Reconnect Google
              </button>
            }
            @if (confirmDisconnect()) {
              <span>Disconnect and delete this property’s imported data?</span>
              <button
                class="mf-btn mf-btn-sm"
                type="button"
                [disabled]="busy()"
                (click)="disconnect()"
              >
                Confirm disconnect
              </button>
              <button class="mf-btn mf-btn-sm" type="button" (click)="confirmDisconnect.set(false)">
                Cancel
              </button>
            } @else {
              <button class="mf-btn mf-btn-sm" type="button" (click)="confirmDisconnect.set(true)">
                Disconnect
              </button>
            }
          </div>
          <form class="mf-filters" aria-label="Search Console report settings" (ngSubmit)="save()">
            <div class="mf-field">
              <label for="search-brand-terms">Brand terms, one per line</label>
              <textarea
                id="search-brand-terms"
                class="mf-input"
                name="terms"
                rows="2"
                maxlength="1700"
                [ngModel]="
                  terms() ??
                  report.brand_terms.join(
                    '
'
                  )
                "
                (ngModelChange)="terms.set($event)"
              ></textarea>
            </div>
            <div class="mf-field">
              <label for="search-min-impressions">Minimum query impressions</label>
              <input
                id="search-min-impressions"
                class="mf-input"
                name="minimum"
                type="number"
                min="1"
                max="1000000"
                required
                [ngModel]="minimum() ?? report.min_impressions"
                (ngModelChange)="minimum.set($event)"
              />
            </div>
            <button
              class="mf-btn mf-btn-sm"
              type="submit"
              [disabled]="busy() || (terms() === null && minimum() === null)"
            >
              Save settings
            </button>
          </form>
          <div class="mf-filters">
            <div class="mf-field">
              <label for="search-goal">Conversion goal</label>
              <select
                id="search-goal"
                name="goal"
                class="mf-select"
                [ngModel]="goal()"
                (ngModelChange)="goal.set($event)"
              >
                <option value="">Select a goal</option>
                @for (item of goals()?.goals ?? []; track item.id) {
                  <option [value]="item.id">
                    {{ item.name }}{{ item.archived_at ? ' (archived)' : '' }}
                  </option>
                }
                @if (goals()?.funnel; as funnel) {
                  <option [value]="funnel.id">Ordered funnel</option>
                }
              </select>
            </div>
            <div class="mf-field">
              <label for="search-brand">Query opportunities</label>
              <select
                id="search-brand"
                name="brand"
                class="mf-select"
                [ngModel]="brand()"
                (ngModelChange)="brand.set($event)"
              >
                <option value="all">All queries</option>
                <option value="brand" [disabled]="!report.brand_terms.length">Brand</option>
                <option value="non_brand" [disabled]="!report.brand_terms.length">Non-brand</option>
              </select>
            </div>
          </div>
          <p class="mf-hint">
            {{ report.coverage.first }} – {{ report.coverage.last }} Pacific time. Google data
            covers {{ report.coverage.imported_days }} of {{ days() }} days. ManyForge Google
            organic visits cover {{ report.coverage.traffic_days }} days.
            @if (goal()) {
              The selected goal covers {{ report.coverage.conversion_days }} days.
            }
            @if (report.coverage.unmapped_visits) {
              {{ report.coverage.unmapped_visits | number }} visits had no browser origin and could
              not be matched.
            }
            @if (report.coverage.capped_days) {
              API limits or unsupported rows affected {{ report.coverage.capped_days }} days.
            }
          </p>
          <p class="mf-hint">
            Country and landing-page filters apply here. Visits and conversions are matched in
            aggregate by page and country. Goals use the first visit of each UTC day.
          </p>
          @if (report.coverage.imported_days) {
            <div class="report-grid">
              <div class="table-scroll">
                <table class="mf-table">
                  <caption>
                    Search performance by country
                  </caption>
                  <thead>
                    <tr>
                      <th scope="col">Country</th>
                      <th scope="col">Impressions</th>
                      <th scope="col">Clicks</th>
                      <th scope="col">Visits</th>
                      <th scope="col">Conversions</th>
                    </tr>
                  </thead>
                  <tbody>
                    @for (row of report.countries; track row.country) {
                      <tr>
                        <th scope="row">{{ row.country || 'Unknown' }}</th>
                        <td>{{ row.impressions | number }}</td>
                        <td>{{ row.clicks | number }}</td>
                        <td>{{ row.visits === null ? '—' : (row.visits | number) }}</td>
                        <td>{{ row.conversions === null ? '—' : (row.conversions | number) }}</td>
                      </tr>
                    } @empty {
                      <tr>
                        <td colspan="5">No search traffic matches these filters.</td>
                      </tr>
                    }
                  </tbody>
                </table>
              </div>
              <div class="table-scroll">
                <table class="mf-table">
                  <caption>
                    Search performance by landing page and country
                  </caption>
                  <thead>
                    <tr>
                      <th scope="col">Landing page</th>
                      <th scope="col">Country</th>
                      <th scope="col">Impressions</th>
                      <th scope="col">Clicks</th>
                      <th scope="col">Visits</th>
                      <th scope="col">Conversions</th>
                      <th scope="col">Avg. position</th>
                    </tr>
                  </thead>
                  <tbody>
                    @for (row of report.pages; track row.origin + row.path + ' ' + row.country) {
                      <tr>
                        <th scope="row" class="page-address">{{ row.origin }}{{ row.path }}</th>
                        <td>{{ row.country || 'Unknown' }}</td>
                        <td>{{ row.impressions | number }}</td>
                        <td>{{ row.clicks | number }}</td>
                        <td>{{ row.visits === null ? '—' : (row.visits | number) }}</td>
                        <td>{{ row.conversions === null ? '—' : (row.conversions | number) }}</td>
                        <td>
                          {{ row.position === null ? '—' : (row.position | number: '1.1-2') }}
                        </td>
                      </tr>
                    } @empty {
                      <tr>
                        <td colspan="7">No landing pages match these filters.</td>
                      </tr>
                    }
                  </tbody>
                </table>
              </div>
              <div class="table-scroll">
                <table class="mf-table">
                  <caption>
                    Brand and non-brand queries
                  </caption>
                  <thead>
                    <tr>
                      <th scope="col">Query group</th>
                      <th scope="col">Impressions</th>
                      <th scope="col">Clicks</th>
                    </tr>
                  </thead>
                  <tbody>
                    @for (row of report.query_brands; track row.brand) {
                      <tr>
                        <th scope="row">{{ brandLabel[row.brand] }}</th>
                        <td>{{ row.impressions | number }}</td>
                        <td>{{ row.clicks | number }}</td>
                      </tr>
                    } @empty {
                      <tr>
                        <td colspan="3">Google provided no query details for these filters.</td>
                      </tr>
                    }
                  </tbody>
                </table>
              </div>
              <div class="table-scroll">
                <table class="mf-table">
                  <caption>
                    Queries at positions 4–20
                  </caption>
                  <thead>
                    <tr>
                      <th scope="col">Query</th>
                      <th scope="col">Query group</th>
                      <th scope="col">Impressions</th>
                      <th scope="col">Clicks</th>
                      <th scope="col">Avg. position</th>
                    </tr>
                  </thead>
                  <tbody>
                    @for (row of report.opportunities; track row.query) {
                      <tr>
                        <th scope="row" class="page-address">{{ row.query }}</th>
                        <td>{{ brandLabel[row.brand] }}</td>
                        <td>{{ row.impressions | number }}</td>
                        <td>{{ row.clicks | number }}</td>
                        <td>{{ row.position | number: '1.1-2' }}</td>
                      </tr>
                    } @empty {
                      <tr>
                        <td colspan="5">
                          No queries match the position and impression thresholds.
                        </td>
                      </tr>
                    }
                  </tbody>
                </table>
              </div>
            </div>
            <p class="mf-hint">
              Google can hide search terms. Query totals reflect the terms Google returned.
            </p>
          }
        }
      }
    </details>
  `,
  styles: [
    `
      .search-console {
        margin-block: 1.25rem;
      }
      summary {
        cursor: pointer;
        font-weight: 600;
      }
      .connection {
        display: flex;
        gap: 0.75rem;
        flex-wrap: wrap;
        align-items: center;
        margin-block: 0.75rem;
      }
      .report-grid {
        display: grid;
        grid-template-columns: minmax(0, 1fr);
        gap: 0.75rem;
      }
      .table-scroll {
        overflow-x: auto;
      }
      caption {
        text-align: start;
        font-weight: 600;
        padding-block: 0.35rem;
      }
      .page-address {
        overflow-wrap: anywhere;
        min-width: 10rem;
      }
    `,
  ],
})
export class SearchConsolePanel {
  readonly businessId = input.required<string>();
  readonly siteId = input.required<string>();
  readonly days = input.required<number>();
  readonly filters = input<AnalyticsFilters>({});

  private api = inject(AnalyticsService);
  private route = inject(ActivatedRoute);
  private router = inject(Router);
  private destroyRef = inject(DestroyRef);

  readonly opened = signal(false);
  readonly choosing = signal(false);
  readonly report = signal<SearchConsoleReport | null>(null);
  readonly goals = signal<AnalyticsGoalSettings | null>(null);
  readonly properties = signal<string[]>([]);
  readonly property = signal('');
  readonly terms = signal<string | null>(null);
  readonly minimum = signal<number | null>(null);
  readonly goal = signal('');
  readonly brand = signal<SearchBrand>('all');
  readonly busy = signal(false);
  readonly loading = signal(false);
  readonly error = signal('');
  readonly confirmDisconnect = signal(false);
  readonly brandLabel = { brand: 'Brand', non_brand: 'Non-brand', unclassified: 'Unclassified' };
  private reload = signal(0);
  private currentReportSite = '';
  private query = computed(() => {
    if (!this.opened()) return null;
    this.reload();
    return [
      this.businessId(),
      this.siteId(),
      this.days(),
      this.filters(),
      this.goal(),
      this.brand(),
    ] as const;
  });

  constructor() {
    toObservable(this.query)
      .pipe(
        switchMap((q) => {
          if (!q) {
            this.loading.set(false);
            return EMPTY;
          }
          const [business, site] = q;
          const id = business + '/' + site;
          if (id !== this.currentReportSite) {
            this.currentReportSite = id;
            this.report.set(null);
            this.goals.set(null);
            this.goal.set('');
            this.brand.set('all');
            this.terms.set(null);
            this.minimum.set(null);
            this.api
              .goals(business, site)
              .pipe(takeUntilDestroyed(this.destroyRef))
              .subscribe({
                next: (goals) => {
                  if (this.currentReportSite === id) this.goals.set(goals);
                },
                error: () => {},
              });
            if (q[4] || q[5] !== 'all') return EMPTY;
          }
          this.loading.set(true);
          return this.api.searchConsoleReport(...q).pipe(
            tap((report) => {
              this.report.set(report);
              this.loading.set(false);
            }),
            catchError(() => {
              this.loading.set(false);
              this.error.set('Could not load Search Console.');
              return EMPTY;
            }),
          );
        }),
        takeUntilDestroyed(this.destroyRef),
      )
      .subscribe();

    if (this.route.snapshot.queryParamMap.get('search_console') === 'select') {
      this.opened.set(true);
      // Required signal inputs are established before the first render.
      queueMicrotask(() => this.loadProperties());
    }
  }

  toggle(event: Event) {
    this.opened.set((event.target as HTMLDetailsElement).open);
  }

  refresh() {
    this.error.set('');
    this.reload.update((n) => n + 1);
  }

  authorize() {
    this.mutate(
      this.api.authorizeSearchConsole(this.businessId(), this.siteId()),
      ({ authorization_url }) => {
        window.location.assign(authorization_url);
      },
      'Could not start Google authorization.',
    );
  }

  private loadProperties() {
    this.choosing.set(true);
    this.mutate(
      this.api.searchConsoleProperties(this.businessId(), this.siteId()),
      ({ properties }) => {
        this.properties.set(properties.map((entry) => entry.property));
      },
      'Could not list properties. Reconnect Google to try again.',
      () => this.choosing.set(false),
    );
  }

  connect() {
    this.mutate(
      this.api.selectSearchConsoleProperty(this.businessId(), this.siteId(), this.property()),
      () => {
        this.choosing.set(false);
        void this.router.navigate([], {
          relativeTo: this.route,
          queryParams: { search_console: null },
          queryParamsHandling: 'merge',
          replaceUrl: true,
        });
        this.refresh();
      },
      'Could not connect this property.',
    );
  }

  save() {
    const existing = this.report();
    if (!existing) return;
    const raw = this.terms();
    const terms =
      raw === null
        ? existing.brand_terms
        : raw
            .split(/\r?\n/)
            .map((term) => term.trim())
            .filter(Boolean);
    const min = this.minimum() ?? existing.min_impressions;
    this.mutate(
      this.api.editSearchConsole(this.businessId(), this.siteId(), terms, min),
      () => {
        this.terms.set(null);
        this.minimum.set(null);
        if (!terms.length) this.brand.set('all');
        this.refresh();
      },
      'Could not save Search Console settings.',
    );
  }

  disconnect() {
    this.mutate(
      this.api.disconnectSearchConsole(this.businessId(), this.siteId()),
      () => {
        this.confirmDisconnect.set(false);
        this.goal.set('');
        this.brand.set('all');
        this.terms.set(null);
        this.minimum.set(null);
        this.refresh();
      },
      'Could not disconnect Search Console.',
    );
  }

  private mutate<T>(
    request: Observable<T>,
    success: (value: T) => void,
    message: string,
    onError?: () => void,
  ) {
    if (this.busy()) return;
    this.busy.set(true);
    this.error.set('');
    request.pipe(takeUntilDestroyed(this.destroyRef)).subscribe({
      next: (value) => {
        this.busy.set(false);
        success(value);
      },
      error: () => {
        this.busy.set(false);
        this.error.set(message);
        onError?.();
      },
    });
  }
}
