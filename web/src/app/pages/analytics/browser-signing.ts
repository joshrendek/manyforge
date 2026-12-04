import { Component, DestroyRef, inject, input, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { AnalyticsService, BrowserSigningStatus, TelemetryClient } from '../../core/analytics.service';

@Component({
  selector: 'mf-browser-signing',
  template: `
    <button type="button" class="mf-btn mf-btn-sm" (click)="toggle()" [attr.aria-expanded]="open()">
      Server forwarding
    </button>
    @if (open()) {
      <div class="forwarding" [attr.aria-label]="'Server forwarding for ' + site().name">
        <p class="mf-hint">
          Sign backend events with a dedicated secret to match the original browser visit on the
          same UTC day.
        </p>
        <p class="mf-hint">
          Match the key in your live snippet. This site's key ends in
          <code>{{ site().publishable_key.slice(-4) }}</code>.
        </p>
        <code class="endpoint">/api/v1/telemetry/ingest/{{ site().publishable_key }}</code>
        @if (busy()) { <p role="status">Loading forwarding settings…</p> }
        @if (error()) { <p class="mf-err" role="alert">{{ error() }}</p> }
        @if (status(); as s) {
          <p data-testid="browser-signing-status">{{ s.enabled ? 'Enabled' : 'Disabled' }}</p>
          @if (s.secret) {
            <p>Copy this secret now. Store it on your server.</p>
            <code data-testid="browser-signing-secret">{{ s.secret }}</code>
            <button type="button" class="mf-btn mf-btn-sm" (click)="copy(s.secret)">Copy secret</button>
            @if (copied()) { <small role="status">Copied</small> }
          }
          @if (confirm(); as action) {
            <p>
              {{ action === 'rotate'
                ? 'Rotating immediately invalidates the current secret.'
                : 'Disabling immediately stops linked event forwarding.' }}
            </p>
            <button type="button" class="mf-btn mf-btn-sm" [disabled]="busy()"
              (click)="save(action === 'rotate')">Confirm {{ action }}</button>
            <button type="button" class="mf-btn mf-btn-sm" (click)="confirm.set(null)">Cancel</button>
          } @else if (s.enabled) {
            <button type="button" class="mf-btn mf-btn-sm" [disabled]="busy()"
              (click)="confirm.set('rotate')">Rotate secret</button>
            <button type="button" class="mf-btn mf-btn-sm" [disabled]="busy()"
              (click)="confirm.set('disable')">Disable forwarding</button>
          } @else {
            <button type="button" class="mf-btn mf-btn-sm" [disabled]="busy()"
              (click)="save(true)">Enable forwarding</button>
          }
        } @else if (!busy() && error()) {
          <button type="button" class="mf-btn mf-btn-sm" (click)="load()">Retry</button>
        }
      </div>
    }
  `,
  styles: `
    .forwarding { margin-top: 0.5rem; }
    .endpoint, code { overflow-wrap: anywhere; }
  `,
})
export class BrowserSigningPanel {
  private api = inject(AnalyticsService);
  private destroyRef = inject(DestroyRef);
  site = input.required<TelemetryClient>();
  businessId = input.required<string>();
  open = signal(false);
  busy = signal(false);
  error = signal('');
  copied = signal(false);
  status = signal<BrowserSigningStatus | null>(null);
  confirm = signal<'rotate' | 'disable' | null>(null);

  toggle(): void {
    if (this.busy()) return;
    const open = !this.open();
    this.open.set(open);
    this.status.set(null);
    this.confirm.set(null);
    this.copied.set(false);
    if (open) this.load();
  }

  load(): void {
    this.busy.set(true);
    this.error.set('');
    this.api.browserSigningStatus(this.businessId(), this.site().id)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({ next: (status) => this.show(status), error: () => this.fail('Could not load forwarding settings.') });
  }

  save(enable: boolean): void {
    this.busy.set(true);
    this.error.set('');
    this.api.setBrowserSigning(this.businessId(), this.site().id, enable)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({ next: (status) => this.show(status), error: () => this.fail('Could not update forwarding settings.') });
  }

  async copy(secret: string): Promise<void> {
    try {
      await navigator.clipboard.writeText(secret);
      this.copied.set(true);
    } catch {
      this.error.set('Clipboard unavailable. Select and copy the secret.');
    }
  }

  private show(status: BrowserSigningStatus): void {
    this.status.set(status);
    this.confirm.set(null);
    this.busy.set(false);
    this.copied.set(false);
  }

  private fail(message: string): void {
    this.error.set(message);
    this.busy.set(false);
  }
}
