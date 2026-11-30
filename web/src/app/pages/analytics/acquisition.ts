import { Component, computed, inject, input, signal } from '@angular/core';
import { takeUntilDestroyed, toObservable } from '@angular/core/rxjs-interop';
import { catchError, EMPTY, switchMap, tap } from 'rxjs';
import { AcquisitionReport, AnalyticsFilters, AnalyticsService } from '../../core/analytics.service';

export const channelLabels: Record<string, string> = {
  paid: 'Paid',
  ai_assistant: 'AI assistant',
  organic_search: 'Organic search',
  social: 'Social',
  referral: 'Referral',
  direct: 'Direct',
};

@Component({
  selector: 'mf-acquisition',
  template: `
    <section aria-labelledby="acquisition-heading" class="acquisition">
      <h2 id="acquisition-heading">Acquisition</h2>
      @if (loading()) {
        <p role="status">Loading acquisition…</p>
      }
      @if (error()) {
        <p class="mf-err" role="alert">Could not load acquisition.</p>
        <button type="button" class="mf-btn mf-btn-sm" (click)="retry()">Retry</button>
      }
      @if (report(); as r) {
        @if (r.series.length === 0) {
          <p class="mf-hint">Acquisition coverage starts {{ r.coverage_from }} (UTC).</p>
        } @else {
          <p class="mf-hint">
            Coverage since {{ r.coverage_from }} (UTC). Today's counts are provisional.
            @if (r.data_as_of) {
              Updated <time [attr.datetime]="r.data_as_of">{{ r.data_as_of }}</time>.
            }
          </p>
          @if (r.event_names.length || eventName()) {
            <div class="mf-field event-select">
              <label for="acquisition-event">Attributed event</label>
              <select
                id="acquisition-event"
                class="mf-select"
                [value]="eventName()"
                (change)="eventName.set($any($event.target).value)"
              >
                <option value="">Visits only</option>
                @for (name of eventNames(); track name) {
                  <option [value]="name">{{ name }}</option>
                }
              </select>
            </div>
          }
          @if (r.event_name) {
            <p data-testid="acquisition-matched">
              {{ r.matched_visits }} visits fired {{ r.event_name }} ({{ r.matched_events }}
              matched events, {{ r.unmatched_events }} unattributed events).
            </p>
          }
          @if (r.visits === 0) {
            <p class="mf-hint">No visits in the measured period.</p>
          } @else {
            <p><strong>{{ r.visits }}</strong> visits</p>
            <svg
              class="acquisition-chart"
              [attr.viewBox]="'0 0 ' + r.series.length * 12 + ' 72'"
              preserveAspectRatio="none"
              role="img"
              aria-label="Daily visits in UTC"
            >
              @for (day of r.series; track day.date; let i = $index) {
                <rect
                  [attr.x]="i * 12"
                  [attr.y]="72 - barHeight(day.visits)"
                  width="10"
                  [attr.height]="barHeight(day.visits)"
                >
                  <title>{{ day.date }} · {{ day.visits }} visits</title>
                </rect>
              }
            </svg>
            <details>
              <summary>Daily visits</summary>
              <table aria-label="Daily visits">
                <thead><tr><th scope="col">Date (UTC)</th><th scope="col">Visits</th></tr></thead>
                <tbody>
                  @for (day of r.series; track day.date) {
                    <tr><td>{{ day.date }}</td><td>{{ day.visits }}</td></tr>
                  }
                </tbody>
              </table>
            </details>

            <div class="acquisition-grid">
              <div>
                <h3>Landing pages</h3>
                @if (r.landing_count > r.landing_pages.length) {
                  <p class="mf-hint">Showing {{ r.landing_pages.length }} of {{ r.landing_count }} pages.</p>
                }
                <table aria-label="Landing pages">
                  <thead>
                    <tr>
                      <th scope="col">Landing page</th>
                      <th scope="col">Visits</th>
                      @if (r.event_name) { <th scope="col">Matched visits</th> }
                    </tr>
                  </thead>
                  <tbody>
                    @for (landing of r.landing_pages; track landing.path) {
                      <tr>
                        <th scope="row">
                          <details class="referrers">
                            <summary>{{ landing.path }}</summary>
                            <table [attr.aria-label]="'Entry referrers for ' + landing.path">
                              <thead>
                                <tr>
                                  <th scope="col">Referrer</th><th scope="col">Visits</th>
                                  @if (r.event_name) { <th scope="col">Matched visits</th> }
                                </tr>
                              </thead>
                              <tbody>
                                @for (referrer of landing.referrers; track referrer.host) {
                                  <tr>
                                    <td>{{ referrer.host || 'No referrer' }}</td>
                                    <td>{{ referrer.visits }}</td>
                                    @if (r.event_name) { <td>{{ referrer.matched_visits }}</td> }
                                  </tr>
                                }
                              </tbody>
                            </table>
                            @if (landing.referrer_count > landing.referrers.length) {
                              <small>Showing {{ landing.referrers.length }} of {{ landing.referrer_count }} referrers.</small>
                            }
                          </details>
                        </th>
                        <td>{{ landing.visits }}</td>
                        @if (r.event_name) { <td>{{ landing.matched_visits }}</td> }
                      </tr>
                    }
                  </tbody>
                </table>
              </div>
              <div>
                <h3>Channels</h3>
                <p class="mf-hint">Each daily visitor has one visit per site and UTC day.</p>
                <table aria-label="Channels">
                  <thead>
                    <tr>
                      <th scope="col">Channel</th><th scope="col">Visits</th>
                      <th scope="col">Daily visitors</th>
                      @if (r.event_name) { <th scope="col">Matched visits</th> }
                    </tr>
                  </thead>
                  <tbody>
                    @for (row of r.channels; track row.channel) {
                      <tr>
                        <th scope="row">{{ channelLabel(row.channel) }}</th>
                        <td>{{ row.visits }}</td><td>{{ row.visitors }}</td>
                        @if (r.event_name) { <td>{{ row.matched_visits }}</td> }
                      </tr>
                    }
                  </tbody>
                </table>
              </div>
            </div>
          }
        }
      }
    </section>
  `,
  styles: `
    .acquisition { margin-top: 1.5rem; }
    .event-select { max-width: 20rem; }
    .acquisition-grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(100%, 25rem), 1fr)); gap: 1rem; }
    .acquisition-grid > div { min-width: 0; }
    .acquisition-chart { display: block; width: 100%; height: 72px; }
    .acquisition-chart rect { fill: var(--mf-accent); }
    summary { cursor: pointer; overflow-wrap: anywhere; }
    table { width: 100%; border-collapse: collapse; text-align: left; }
    th, td { padding: 0.45rem; border-bottom: 1px solid var(--mf-border); vertical-align: top; }
    .referrers table { margin-top: 0.35rem; font-size: var(--mf-fs-xs); }
  `,
})
export class AcquisitionPanel {
  private api = inject(AnalyticsService);
  businessId = input.required<string>();
  siteId = input.required<string>();
  days = input.required<number>();
  filters = input<AnalyticsFilters>({});
  eventName = signal('');
  private attempts = signal(0);
  private currentSite = '';
  report = signal<AcquisitionReport | null>(null);
  loading = signal(false);
  error = signal(false);
  private peak = computed(() => Math.max(1, ...(this.report()?.series ?? []).map((day) => day.visits)));
  eventNames = computed(() => {
    const names = this.report()?.event_names ?? [];
    const current = this.eventName();
    return current && !names.includes(current) ? [current, ...names] : names;
  });

  constructor() {
    const request = computed(() => ({
      business: this.businessId(),
      site: this.siteId(),
      days: this.days(),
      filters: this.filters(),
      event: this.eventName(),
      attempt: this.attempts(),
    }));
    toObservable(request)
      .pipe(
        tap(({ business, site }) => {
          const scope = `${business}/${site}`;
          if (this.currentSite !== scope) {
            this.currentSite = scope;
            this.report.set(null);
          }
          this.loading.set(true);
          this.error.set(false);
        }),
        switchMap(({ business, site, days, filters, event }) =>
          this.api.acquisition(business, site, days, event, filters).pipe(
            catchError(() => {
              this.error.set(true);
              this.loading.set(false);
              return EMPTY;
            }),
          ),
        ),
        takeUntilDestroyed(),
      )
      .subscribe((report) => {
        this.report.set(report);
        this.loading.set(false);
      });
  }

  retry(): void {
    this.attempts.update((attempt) => attempt + 1);
  }

  barHeight(visits: number): number {
    return visits ? Math.max(2, (72 * visits) / this.peak()) : 0;
  }

  channelLabel(channel: string): string {
    return channelLabels[channel] ?? channel;
  }
}
