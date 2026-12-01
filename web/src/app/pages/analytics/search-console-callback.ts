import { Location } from '@angular/common';
import { Component, DestroyRef, inject, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { ActivatedRoute, Router, RouterLink } from '@angular/router';
import { AnalyticsService } from '../../core/analytics.service';

@Component({
  selector: 'mf-search-console-callback',
  imports: [RouterLink],
  template: `
    <section class="mf-card">
      <h1>Google Search Console</h1>
      @if (failed()) {
        <p class="mf-err" role="alert">
          Could not complete authorization. Open your site and reconnect Google Search Console.
        </p>
        <a class="mf-btn mf-btn-sm" routerLink="/analytics">Back to Analytics</a>
      } @else {
        <p role="status">Completing Google authorization…</p>
      }
    </section>
  `,
})
export class SearchConsoleCallback {
  private route = inject(ActivatedRoute);
  private router = inject(Router);
  private location = inject(Location);
  private analytics = inject(AnalyticsService);
  private destroyRef = inject(DestroyRef);
  readonly failed = signal(false);

  constructor() {
    const params = new URLSearchParams(this.route.snapshot.fragment ?? '');
    this.location.replaceState('/analytics/search-console/callback');
    const code = params.get('code');
    const state = params.get('state');
    if (!code || !state) {
      this.failed.set(true);
      return;
    }
    this.analytics
      .completeSearchConsole(state, code)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: ({ business_id, site_id }) =>
          void this.router.navigate(['/analytics', business_id, site_id], {
            queryParams: { search_console: 'select' },
            replaceUrl: true,
          }),
        error: () => this.failed.set(true),
      });
  }
}
