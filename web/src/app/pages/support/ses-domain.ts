import { HttpErrorResponse } from '@angular/common/http';
import { Component, DestroyRef, inject, input, output, signal } from '@angular/core';
import { takeUntilDestroyed } from '@angular/core/rxjs-interop';
import { FormsModule } from '@angular/forms';
import { EmailDomain, SESDomainAction, TicketService } from '../../core/ticket.service';
import { StatusPill } from '../../ui/status-pill/status-pill';

type Provider = NonNullable<EmailDomain['support_provider']>;
const senderActions = {
  legacy: 'use_legacy',
  ses: 'use_ses',
  managed_ses: 'use_managed',
} as const;

// Enabling the SES receiver and changing the sender are separate operations.
// Neither action changes DNS or removes the old receiving route.
@Component({
  selector: 'app-ses-domain',
  imports: [FormsModule, StatusPill],
  template: `
    @let d = domain();
    @let owned = d.verification === 'verified';
    @if (d.managed_ses; as ses) {
      <section data-testid="ses-identity">
        <div class="row">
          <h3>Managed Amazon SES</h3>
          <mf-status-pill
            [tone]="ses.status === 'verified' ? 'success' : 'neutral'"
            [label]="
              ses.status === 'unconfigured'
                ? 'Not connected'
                : ses.status === 'verified'
                  ? 'Verified'
                  : 'Pending verification'
            "
            data-testid="ses-status"
          />
          @if (ses.region) {
            <span class="mf-hint">{{ ses.region }}</span>
          }
          <button
            class="mf-btn mf-btn-ghost mf-btn-sm"
            type="button"
            data-testid="ses-provision"
            [disabled]="!!busy() || !owned"
            (click)="update(ses.status === 'unconfigured' ? 'provision' : 'refresh')"
          >
            {{
              busy() === 'provision'
                ? 'Connecting…'
                : busy() === 'refresh'
                  ? 'Refreshing…'
                  : ses.status === 'unconfigured'
                    ? 'Connect domain'
                    : 'Refresh status'
            }}
          </button>
        </div>
        @if (ses.status === 'unconfigured') {
          <p class="mf-hint">
            Connect this domain to get the DNS records for sending through ManyForge. This leaves
            your current mail routing in place.
          </p>
        } @else {
          <details [open]="ses.status !== 'verified'" data-testid="ses-dns-checklist">
            <summary>Amazon SES DNS records</summary>
            <p class="mf-hint">
              Publish the CNAME records to let Amazon sign outgoing mail with DKIM. Then refresh the
              status.
            </p>
            @for (record of ses.records; track record.name + record.type) {
              @if (record.type === 'CNAME') {
                <div class="record" data-testid="ses-dkim">
                  <span>CNAME</span><code>{{ record.name }}</code
                  ><code>{{ record.value }}</code>
                </div>
              }
            }
            @if (d.mode === 'provider_route') {
              @for (record of ses.records; track record.name + record.type) {
                @if (record.type === 'MX') {
                  <p class="mf-hint">
                    Change the MX record only after you enable receiving and prepare the inbox. This
                    routes all incoming mail for {{ d.domain }} to Amazon SES.
                  </p>
                  <div class="record" data-testid="ses-mx">
                    <span>MX</span><code>{{ record.name }}</code
                    ><code>{{ record.value }}</code>
                  </div>
                }
              }
            }
          </details>
          @if (d.mode === 'provider_route' && (ses.status === 'verified' || ses.receiving)) {
            <div class="row">
              <span>Receive support mail through SES</span>
              <mf-status-pill
                [label]="ses.receiving ? 'Enabled' : 'Off'"
                [tone]="ses.receiving ? 'success' : 'neutral'"
                data-testid="ses-receiving-status"
              />
              <button
                type="button"
                class="mf-btn mf-btn-ghost mf-btn-sm"
                data-testid="ses-receiving"
                [disabled]="!!busy() || (!owned && !ses.receiving)"
                (click)="update(ses.receiving ? 'disable_receiving' : 'enable_receiving')"
              >
                {{ ses.receiving ? 'Disable receiving' : 'Enable receiving' }}
              </button>
            </div>
            <p class="mf-hint">
              @if (ses.receiving) {
                If your MX record points to SES, disabling receiving stops new tickets from arriving
                through SES.
              } @else {
                This enables incoming mail in ManyForge. Your administrator must also set up SES
                receipt rules and DNS.
              }
            </p>
          }
        }
      </section>
    }
    @if (d.mode === 'provider_route') {
      <section data-testid="support-sender">
        <div class="row">
          <label [for]="'sender-' + d.id">Send support replies through</label>
          <select
            class="mf-select"
            [id]="'sender-' + d.id"
            data-testid="support-provider"
            [ngModel]="draft() ?? d.support_provider ?? 'legacy'"
            (ngModelChange)="draft.set($event); error.set('')"
            [disabled]="!!busy()"
          >
            <option value="legacy">Default (Resend)</option>
            <option value="ses" [disabled]="!owned">Business Amazon SES profile</option>
            @if (d.managed_ses || d.support_provider === 'managed_ses') {
              <option
                value="managed_ses"
                [disabled]="!owned || d.managed_ses?.status !== 'verified'"
              >
                Managed Amazon SES
              </option>
            }
          </select>
          <button
            type="button"
            class="mf-btn mf-btn-ghost mf-btn-sm"
            data-testid="support-provider-save"
            [disabled]="
              !!busy() ||
              !draft() ||
              draft() === (d.support_provider ?? 'legacy') ||
              (draft() === 'managed_ses' && d.managed_ses?.status !== 'verified')
            "
            (click)="saveSender()"
          >
            Save sender
          </button>
        </div>
        <p class="mf-hint">
          @switch (draft() ?? d.support_provider) {
            @case ('ses') {
              Use this business’s verified Amazon SES sending profile from Mailing settings.
            }
            @case ('managed_ses') {
              ManyForge sends through the shared AWS account.
            }
            @default {
              Resend uses this business’s verified Resend sending profile.
            }
          }
          Changing the sender leaves incoming mail routing in place. If multiple domains use SES,
          the oldest custom address among them sends support replies for the business.
        </p>
      </section>
    }
    @if (error()) {
      <p class="mf-err" role="alert" data-testid="ses-domain-error">{{ error() }}</p>
    }
  `,
  styles: `
    :host {
      display: grid;
      width: 100%;
      min-width: 0;
      gap: var(--mf-space-3);
    }
    section {
      display: grid;
      min-width: 0;
      gap: var(--mf-space-2);
      border: 1px solid var(--mf-border);
      padding: var(--mf-space-3);
      border-radius: var(--mf-radius);
      font-size: var(--mf-fs-sm);
    }
    h3,
    p {
      margin: 0;
      font-size: inherit;
    }
    .row {
      display: flex;
      align-items: center;
      flex-wrap: wrap;
      gap: var(--mf-space-2);
    }
    select {
      width: auto;
      max-width: 100%;
    }
    summary {
      cursor: pointer;
      margin-bottom: var(--mf-space-2);
    }
    .record {
      display: grid;
      grid-template-columns: auto 1fr 1fr;
      gap: var(--mf-space-3);
      padding: var(--mf-space-2) 0;
      font-size: var(--mf-fs-xs);
      overflow-wrap: anywhere;
    }
    @media (max-width: 720px) {
      .record {
        grid-template-columns: 1fr;
      }
    }
  `,
})
export class SESDomainComponent {
  private readonly api = inject(TicketService);
  private readonly destroyRef = inject(DestroyRef);
  readonly domain = input.required<EmailDomain>();
  readonly updated = output<EmailDomain>();
  readonly draft = signal<Provider | null>(null);
  readonly busy = signal<SESDomainAction | null>(null);
  readonly error = signal('');

  saveSender(): void {
    const sender = this.draft();
    if (sender) this.update(senderActions[sender]);
  }

  update(action: SESDomainAction): void {
    const domain = this.domain();
    if (this.busy()) return;
    if (
      domain.verification !== 'verified' &&
      action !== 'use_legacy' &&
      action !== 'disable_receiving'
    )
      return;
    this.busy.set(action);
    this.error.set('');
    this.api
      .updateSESDomain(domain.business_id, domain.id, action)
      .pipe(takeUntilDestroyed(this.destroyRef))
      .subscribe({
        next: (updated) => {
          this.busy.set(null);
          if (action.startsWith('use_')) this.draft.set(null);
          this.updated.emit(updated);
        },
        error: (e: HttpErrorResponse) => {
          this.busy.set(null);
          if (e.status === 403 || e.status === 404) {
            this.error.set('You do not have access to this operation.');
          } else if (action === 'use_ses' && (e.status === 400 || e.status === 409)) {
            this.error.set(
              'Verify the Amazon SES profile for this business in Mailing settings first.',
            );
          } else if (e.status === 400) {
            this.error.set(
              'Make sure that the ownership TXT record is still published and that your administrator enabled SES.',
            );
          } else if (e.status === 409) {
            this.error.set('Refresh the domain status and make sure that the domain is verified.');
          } else {
            this.error.set('Could not update Amazon SES. Try again or contact your administrator.');
          }
        },
      });
  }
}
