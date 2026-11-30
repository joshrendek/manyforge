import { Component, DestroyRef, computed, inject, input, signal } from '@angular/core';
import { takeUntilDestroyed, toObservable } from '@angular/core/rxjs-interop';
import { FormsModule } from '@angular/forms';
import { catchError, EMPTY, Observable, switchMap, tap } from 'rxjs';
import {
  AnalyticsFilters,
  AnalyticsGoal,
  AnalyticsGoalInput,
  AnalyticsGoalSettings,
  AnalyticsService,
  ConversionReport,
} from '../../core/analytics.service';
import { channelLabels } from './acquisition';

@Component({
  selector: 'mf-conversions',
  imports: [FormsModule],
  template: `
    <section aria-labelledby="conversions-heading" class="conversions">
      <h2 id="conversions-heading">Conversions</h2>
      @if (loadError()) {
        <p class="mf-err" role="alert">Could not load goal settings.</p>
        <button type="button" class="mf-btn mf-btn-sm" (click)="refresh()">Retry</button>
      }
      @if (settings(); as settings) {
        <details class="configuration">
          <summary>Manage goals and funnel</summary>
          @if (saveError()) {
            <p class="mf-err" role="alert">{{ saveError() }}</p>
          }
          @if (notice()) {
            <p role="status">{{ notice() }}</p>
          }
          <form class="mf-filters" aria-label="Create a goal" (ngSubmit)="create()">
            <div class="mf-field">
              <label for="new-goal-name">Goal name</label>
              <input
                id="new-goal-name"
                class="mf-input"
                name="goalName"
                required
                maxlength="80"
                [ngModel]="name()"
                (ngModelChange)="name.set($event)"
              />
            </div>
            <div class="mf-field">
              <label for="new-goal-kind">Goal type</label>
              <select
                id="new-goal-kind"
                class="mf-select"
                name="goalKind"
                [ngModel]="kind()"
                (ngModelChange)="kind.set($event)"
              >
                <option value="event">Custom event</option>
                <option value="pageview">Page path</option>
              </select>
            </div>
            <div class="mf-field">
              <label for="new-goal-matcher">{{
                kind() === 'event' ? 'Event name' : 'Page path'
              }}</label>
              <input
                id="new-goal-matcher"
                class="mf-input"
                name="matcher"
                required
                [attr.maxlength]="kind() === 'event' ? 64 : 512"
                [placeholder]="kind() === 'event' ? 'signup_created' : '/pricing'"
                [ngModel]="matcher()"
                (ngModelChange)="matcher.set($event)"
              />
            </div>
            <button
              type="submit"
              class="mf-btn mf-btn-sm"
              [disabled]="
                busy() || !name().trim() || !matcher().trim() || activeGoals().length >= 20
              "
            >
              Create goal
            </button>
          </form>
          @if (activeGoals().length >= 20) {
            <p class="mf-hint">20 active goals. Archive a goal to add another.</p>
          }
          @if (settings.goals.length) {
            <ul class="goal-list">
              @for (g of settings.goals; track g.id) {
                <li>
                  @if (editing() === g.id) {
                    <form aria-label="Rename goal" (ngSubmit)="rename(g)" class="mf-filters">
                      <label [for]="'rename-goal-' + g.id">Goal name</label>
                      <input
                        class="mf-input"
                        [id]="'rename-goal-' + g.id"
                        name="rename"
                        maxlength="80"
                        required
                        [ngModel]="renameTo()"
                        (ngModelChange)="renameTo.set($event)"
                      />
                      <button
                        type="submit"
                        class="mf-btn mf-btn-sm"
                        [disabled]="busy() || !renameTo().trim()"
                      >
                        Save name
                      </button>
                      <button type="button" class="mf-btn mf-btn-sm" (click)="editing.set('')">
                        Cancel
                      </button>
                    </form>
                  } @else {
                    <strong>{{ g.name }}</strong> <code>{{ g.matcher }}</code>
                    @if (g.archived_at) {
                      <span>Archived</span>
                    }
                    <button
                      type="button"
                      class="mf-btn mf-btn-sm"
                      [attr.aria-label]="'Rename ' + g.name"
                      (click)="startRename(g)"
                    >
                      Rename
                    </button>
                    @if (archiving() === g.id) {
                      <button
                        type="button"
                        class="mf-btn mf-btn-sm"
                        [disabled]="busy()"
                        (click)="archive(g)"
                      >
                        Confirm archive
                      </button>
                      <button type="button" class="mf-btn mf-btn-sm" (click)="archiving.set('')">
                        Cancel
                      </button>
                    } @else if (!g.archived_at) {
                      <button
                        type="button"
                        class="mf-btn mf-btn-sm"
                        [attr.aria-label]="'Archive ' + g.name"
                        (click)="archiving.set(g.id)"
                      >
                        Archive
                      </button>
                    }
                  }
                </li>
              }
            </ul>
            @if (settings.more_goals) {
              <p class="mf-hint">
                Showing active goals and the most recently created archived goals.
              </p>
            }
          }
          @if (activeGoals().length >= 2) {
            <h3>Ordered funnel</h3>
            <form
              class="mf-filters"
              aria-label="Set up an ordered funnel"
              (ngSubmit)="saveFunnel()"
            >
              <div class="mf-field">
                <label for="funnel-first">First goal</label>
                <select
                  id="funnel-first"
                  class="mf-select"
                  name="firstGoal"
                  [ngModel]="firstGoal()"
                  (ngModelChange)="firstGoal.set($event)"
                >
                  <option value="">Select a goal</option>
                  @for (g of activeGoals(); track g.id) {
                    <option [value]="g.id">{{ g.name }}</option>
                  }
                </select>
              </div>
              <div class="mf-field">
                <label for="funnel-second">Second goal</label>
                <select
                  id="funnel-second"
                  class="mf-select"
                  name="secondGoal"
                  [ngModel]="secondGoal()"
                  (ngModelChange)="secondGoal.set($event)"
                >
                  <option value="">Select a goal</option>
                  @for (g of activeGoals(); track g.id) {
                    <option [value]="g.id">{{ g.name }}</option>
                  }
                </select>
              </div>
              <button
                type="submit"
                class="mf-btn mf-btn-sm"
                [disabled]="busy() || !firstGoal() || !secondGoal() || firstGoal() === secondGoal()"
              >
                Save funnel
              </button>
              @if (settings.funnel) {
                <button
                  type="button"
                  class="mf-btn mf-btn-sm"
                  [disabled]="busy()"
                  (click)="clearFunnel()"
                >
                  Clear funnel
                </button>
              }
            </form>
          }
        </details>

        @if (settings.goals.length) {
          <div class="mf-filters">
            <div class="mf-field">
              <label for="conversion-selection">Conversion report</label>
              <select
                id="conversion-selection"
                class="mf-select"
                [value]="selection()"
                (change)="requested.set($any($event.target).value)"
              >
                @for (g of settings.goals; track g.id) {
                  <option [value]="g.id">
                    {{ g.name }}{{ g.archived_at ? ' (archived)' : '' }}
                  </option>
                }
                @if (settings.funnel) {
                  <option value="funnel">Ordered funnel</option>
                }
              </select>
            </div>
          </div>
        } @else {
          <p class="mf-hint">Create a goal to measure conversions from an event or pageview.</p>
        }
      }
      @if (loading()) {
        <p role="status">Loading conversions…</p>
      }
      @if (reportError()) {
        <p class="mf-err" role="alert">Could not load conversions.</p>
        <button class="mf-btn mf-btn-sm" type="button" (click)="refresh()">Retry</button>
      }
      @if (report(); as data) {
        <p class="mf-hint">
          Visits qualify from {{ utc(data.eligible_since) }}. Today’s counts are provisional.
          @if (data.data_as_of) {
            Updated {{ utc(data.data_as_of) }}.
          }
        </p>
        @if (loading() || reportError()) {
          <p class="mf-hint">Showing the last successful report.</p>
        }
        @if (data.series.length === 0) {
          <p class="mf-hint">There are no measured days for this goal in the selected period.</p>
        } @else {
          <p data-testid="conversion-totals">
            <strong>{{ data.converted }} of {{ data.visits }}</strong> eligible visits converted ({{
              rate(data.rate)
            }}). {{ data.goal_events }}
            {{ reportSelection() === 'funnel' ? 'first-step hits' : 'goal hits' }}.
            @if (!reportFiltered() && data.unmatched_events) {
              {{ data.unmatched_events }} unattributed event hits.
            }
          </p>
          @if (reportSelection() === 'funnel') {
            <p data-testid="conversion-funnel">
              {{ data.step_one }} reached {{ reportFirst() }} ({{ rate(data.step_one_rate) }}).
              {{ data.converted }} then reached {{ reportSecond() }} ({{
                rate(data.step_two_rate)
              }}
              of the first step).
            </p>
          }
          @if (data.comparison.complete) {
            <p class="mf-hint">
              Previous period {{ data.comparison.from }} – {{ data.comparison.to }}:
              {{ data.comparison.converted }} of {{ data.comparison.visits }} ({{
                rate(data.comparison.rate)
              }}).
            </p>
          } @else {
            <p class="mf-hint">The previous-period comparison needs more measured days.</p>
          }

          <details>
            <summary>Daily conversions</summary>
            <table aria-label="Daily conversions">
              <thead>
                <tr>
                  <th scope="col">Date (UTC)</th>
                  <th scope="col">Visits</th>
                  <th scope="col">Converted</th>
                  <th scope="col">Rate</th>
                </tr>
              </thead>
              <tbody>
                @for (day of data.series; track day.date) {
                  <tr>
                    <th scope="row">{{ day.date }}</th>
                    <td>{{ day.visits }}</td>
                    <td>{{ day.converted }}</td>
                    <td>{{ rate(day.rate) }}</td>
                  </tr>
                }
              </tbody>
            </table>
          </details>

          <div class="conversion-grid">
            @for (panel of breakdowns(); track panel.label) {
              <div>
                <h3>{{ panel.label }}</h3>
                @if (panel.rows.length) {
                  <table [attr.aria-label]="panel.label">
                    <thead>
                      <tr>
                        <th scope="col">{{ panel.dimension }}</th>
                        <th scope="col">Visits</th>
                        <th scope="col">Converted</th>
                        <th scope="col">Rate</th>
                      </tr>
                    </thead>
                    <tbody>
                      @for (row of panel.rows; track row.value) {
                        <tr>
                          <th scope="row">
                            {{ panel.channel ? channelLabel(row.value) : row.value }}
                          </th>
                          <td>{{ row.visits }}</td>
                          <td>{{ row.converted }}</td>
                          <td>{{ rate(row.rate) }}</td>
                        </tr>
                      }
                    </tbody>
                  </table>
                } @else {
                  <p class="mf-hint">No eligible visits.</p>
                }
              </div>
            }
          </div>
        }
      }
    </section>
  `,
  styles: `
    .conversions {
      margin-top: 1.5rem;
    }
    summary {
      cursor: pointer;
    }
    .configuration {
      margin-bottom: 0.75rem;
    }
    .goal-list {
      padding-inline-start: 1.25rem;
    }
    .goal-list li {
      margin-block: 0.35rem;
    }
    .goal-list button,
    .goal-list code {
      margin-inline-start: 0.5rem;
    }
    .conversion-grid {
      display: grid;
      gap: 1rem;
      grid-template-columns: repeat(auto-fit, minmax(min(100%, 20rem), 1fr));
    }
    table {
      width: 100%;
      border-collapse: collapse;
      text-align: left;
      overflow-wrap: anywhere;
    }
    th,
    td {
      padding: 0.45rem;
      border-bottom: 1px solid var(--mf-border);
    }
  `,
})
export class ConversionsPanel {
  businessId = input.required<string>();
  siteId = input.required<string>();
  days = input.required<number>();
  filters = input.required<AnalyticsFilters>();
  private api = inject(AnalyticsService);
  private destroyRef = inject(DestroyRef);
  private attempts = signal(0);
  private scope = '';

  settings = signal<AnalyticsGoalSettings | null>(null);
  report = signal<ConversionReport | null>(null);
  reportSelection = signal('');
  reportFirst = signal('');
  reportSecond = signal('');
  reportFiltered = signal(false);
  requested = signal('');
  loading = signal(false);
  loadError = signal(false);
  reportError = signal(false);
  saveError = signal('');
  notice = signal('');
  busy = signal(false);
  name = signal('');
  matcher = signal('');
  kind = signal<AnalyticsGoalInput['kind']>('event');
  editing = signal('');
  archiving = signal('');
  renameTo = signal('');
  firstGoal = signal('');
  secondGoal = signal('');

  activeGoals = computed(() => (this.settings()?.goals ?? []).filter((g) => !g.archived_at));
  selection = computed(() => {
    const goals = this.settings()?.goals ?? [];
    const id = this.requested();
    if (id === 'funnel' && this.settings()?.funnel) return id;
    if (goals.some((g) => g.id === id)) return id;
    return this.activeGoals()[0]?.id ?? goals[0]?.id ?? '';
  });
  firstName = computed(() => this.goalName(this.settings()?.funnel?.first_goal_id));
  secondName = computed(() => this.goalName(this.settings()?.funnel?.second_goal_id));
  breakdowns = computed(() => [
    {
      label: 'Conversions by landing page',
      dimension: 'Landing page',
      channel: false,
      rows: this.report()?.landing_pages ?? [],
    },
    {
      label: 'Conversions by channel',
      dimension: 'Channel',
      channel: true,
      rows: this.report()?.channels ?? [],
    },
  ]);

  constructor() {
    const scope = computed(() => ({
      business: this.businessId(),
      site: this.siteId(),
      attempt: this.attempts(),
    }));
    toObservable(scope)
      .pipe(
        tap(({ business, site }) => {
          const next = `${business}/${site}`;
          if (this.scope !== next) {
            this.scope = next;
            this.settings.set(null);
            this.report.set(null);
            this.requested.set('');
            this.busy.set(false);
            this.saveError.set('');
            this.notice.set('');
            this.editing.set('');
            this.archiving.set('');
          }
          this.loadError.set(false);
        }),
        switchMap(({ business, site }) =>
          this.api.goals(business, site).pipe(
            catchError(() => {
              this.loadError.set(true);
              return EMPTY;
            }),
          ),
        ),
        takeUntilDestroyed(),
      )
      .subscribe((settings) => {
        this.settings.set(settings);
        this.firstGoal.set(settings.funnel?.first_goal_id ?? '');
        this.secondGoal.set(settings.funnel?.second_goal_id ?? '');
      });

    const reportRequest = computed(() => ({
      business: this.businessId(),
      site: this.siteId(),
      days: this.days(),
      filters: this.filters(),
      selection: this.selection(),
      attempt: this.attempts(),
    }));
    toObservable(reportRequest)
      .pipe(
        tap(({ selection }) => {
          this.loading.set(Boolean(selection));
          this.reportError.set(false);
          if (!selection) this.report.set(null);
        }),
        switchMap(({ business, site, days, filters, selection }) =>
          selection
            ? this.api.conversions(business, site, days, filters, selection).pipe(
                catchError(() => {
                  this.reportError.set(true);
                  this.loading.set(false);
                  return EMPTY;
                }),
              )
            : EMPTY,
        ),
        takeUntilDestroyed(),
      )
      .subscribe((report) => {
        this.report.set(report);
        this.reportSelection.set(this.selection());
        this.reportFirst.set(this.firstName());
        this.reportSecond.set(this.secondName());
        this.reportFiltered.set(Object.values(this.filters()).some(Boolean));
        this.loading.set(false);
      });
  }

  rate(value: number | null): string {
    return value === null ? '—' : `${value.toFixed(1)}%`;
  }
  utc(value: string): string {
    return value.slice(0, 16).replace('T', ' ') + ' UTC';
  }
  channelLabel(channel: string): string {
    return channelLabels[channel] ?? channel;
  }
  refresh(): void {
    this.attempts.update((n) => n + 1);
  }

  create(): void {
    const name = this.name().trim();
    const matcher = this.matcher().trim();
    if (!name || !matcher || this.busy()) return;
    this.save(
      this.api.createGoal(this.businessId(), this.siteId(), { name, kind: this.kind(), matcher }),
      (created) => {
        this.name.set('');
        this.matcher.set('');
        this.requested.set(created.id);
      },
      'Goal created.',
    );
  }

  startRename(goal: AnalyticsGoal): void {
    this.editing.set(goal.id);
    this.renameTo.set(goal.name);
  }

  rename(goal: AnalyticsGoal): void {
    const name = this.renameTo().trim();
    if (!name || this.busy()) return;
    this.save(
      this.api.editGoal(this.businessId(), this.siteId(), goal.id, { name }),
      () => this.editing.set(''),
      'Goal renamed.',
    );
  }

  archive(goal: AnalyticsGoal): void {
    if (this.busy()) return;
    this.save(
      this.api.editGoal(this.businessId(), this.siteId(), goal.id, { archive: true }),
      () => this.archiving.set(''),
      'Goal archived.',
    );
  }

  saveFunnel(): void {
    const first = this.firstGoal();
    const second = this.secondGoal();
    if (!first || !second || first === second || this.busy()) return;
    this.save(
      this.api.setFunnel(this.businessId(), this.siteId(), first, second),
      () => this.requested.set('funnel'),
      'Funnel saved.',
    );
  }

  clearFunnel(): void {
    if (this.busy()) return;
    this.save(
      this.api.setFunnel(this.businessId(), this.siteId(), null, null),
      () => this.requested.set(''),
      'Funnel cleared.',
    );
  }

  private goalName(id?: string): string {
    return this.settings()?.goals.find((g) => g.id === id)?.name ?? 'goal';
  }

  private save<T>(request: Observable<T>, onSuccess: (value: T) => void, message: string): void {
    this.busy.set(true);
    this.saveError.set('');
    this.notice.set('');
    const scope = this.scope;
    request.pipe(takeUntilDestroyed(this.destroyRef)).subscribe({
      next: (value) => {
        if (this.scope !== scope) return;
        onSuccess(value);
        this.notice.set(message);
        this.busy.set(false);
        this.refresh();
      },
      error: () => {
        if (this.scope !== scope) return;
        this.saveError.set('Could not save the change. Check the goal fields and try again.');
        this.busy.set(false);
      },
    });
  }
}
