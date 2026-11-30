import { Component, computed, inject, input, output, signal } from '@angular/core';
import { takeUntilDestroyed, toObservable } from '@angular/core/rxjs-interop';
import { catchError, EMPTY, switchMap, tap } from 'rxjs';
import {
  AnalyticsFilters,
  AnalyticsService,
  PagesByCountryReport,
} from '../../core/analytics.service';

@Component({
  selector: 'mf-pages-by-country',
  template: `
    <section aria-labelledby="pages-country-heading" class="page-countries">
      <h2 id="pages-country-heading">Page by country</h2>
      @if (loading()) {
        <p role="status">Loading page views by country…</p>
      }
      @if (failed()) {
        <p class="mf-err" role="alert">Could not load page views by country.</p>
        <button class="mf-btn mf-btn-sm" type="button" (click)="retry()">Retry</button>
      }
      @if (report(); as data) {
        @if (!data.measured) {
          <p class="mf-hint">
            There are no measured days in this selection. Coverage starts
            {{ data.coverage_from }} (UTC).
          </p>
        } @else if (!data.rows.length) {
          <p class="mf-hint">No pageviews in this selection.</p>
        } @else {
          <p class="mf-hint">
            Country comes from the entry pageview. Showing up to 20 page and country pairs.
          </p>
          <table aria-label="Page by country">
            <thead>
              <tr>
                <th scope="col">Page</th>
                <th scope="col">Country</th>
                <th scope="col">Pageviews</th>
                <th scope="col">Peak daily visitors</th>
                <th scope="col">Pageview share</th>
              </tr>
            </thead>
            <tbody>
              @for (row of data.rows; track row.country + '/' + row.path) {
                <tr>
                  <th scope="row">{{ row.path }}</th>
                  <td>
                    <button
                      class="mf-btn mf-btn-sm"
                      type="button"
                      (click)="countrySelected.emit(row.country)"
                    >
                      {{ row.country || 'Unknown' }}
                    </button>
                  </td>
                  <td>{{ row.pageviews }}</td>
                  <td>{{ row.visitors }}</td>
                  <td>{{ row.share.toFixed(1) }}%</td>
                </tr>
              }
            </tbody>
          </table>
        }
      }
    </section>
  `,
  styles: `
    .page-countries {
      margin-top: 1.5rem;
      overflow-x: auto;
    }
    table {
      border-collapse: collapse;
      text-align: left;
      width: 100%;
    }
    th,
    td {
      padding: 0.45rem;
      border-bottom: 1px solid var(--mf-border);
    }
  `,
})
export class PagesByCountryPanel {
  businessId = input.required<string>();
  siteId = input.required<string>();
  days = input.required<number>();
  filters = input.required<AnalyticsFilters>();
  countrySelected = output<string>();
  private api = inject(AnalyticsService);
  private attempts = signal(0);
  private scope = '';
  report = signal<PagesByCountryReport | null>(null);
  failed = signal(false);
  loading = signal(false);

  constructor() {
    const request = computed(() => ({
      business: this.businessId(),
      site: this.siteId(),
      days: this.days(),
      filters: this.filters(),
      attempt: this.attempts(),
    }));
    toObservable(request)
      .pipe(
        tap(({ business, site }) => {
          const scope = `${business}/${site}`;
          if (scope !== this.scope) {
            this.scope = scope;
            this.report.set(null);
          }
          this.loading.set(true);
          this.failed.set(false);
        }),
        switchMap(({ business, site, days, filters }) =>
          this.api.pagesByCountry(business, site, days, filters).pipe(
            catchError(() => {
              this.loading.set(false);
              this.failed.set(true);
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
}
