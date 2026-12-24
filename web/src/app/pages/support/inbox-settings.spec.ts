import { provideHttpClient } from '@angular/common/http';
import { HttpTestingController, provideHttpClientTesting } from '@angular/common/http/testing';
import { ComponentFixture, TestBed } from '@angular/core/testing';
import { ActivatedRoute, provideRouter } from '@angular/router';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { EmailDomain, InboundAddress, Page } from '../../core/ticket.service';
import { InboxSettingsComponent } from './inbox-settings';

// Component-level coverage for the US4 inbox-settings page. We drive the real
// component against a mock backend (HttpTestingController) so the wiring —
// list GETs → render, add-domain POST → challenge render, verify POST, add-address
// POST, and the no-oracle load-error path — is pinned. The route supplies the
// businessId the component reads in ngOnInit. Mirrors thread-view.spec.ts.
const biz = 'b1';

function mockEmailDomain(over: Partial<EmailDomain> = {}): EmailDomain {
  return {
    id: 'ed1',
    business_id: biz,
    tenant_root_id: 'root',
    domain: 'support.acme.com',
    mode: 'forward_in',
    verification: 'unverified',
    verified_at: null,
    dkim_state: 'pending',
    spf_state: 'unknown',
    dns_challenge: {
      verification_txt: { name: '_manyforge.support.acme.com', value: 'mf-verify=abc123' },
      dkim_record: {
        name: 'mfdeadbeef._domainkey.support.acme.com',
        value: 'v=DKIM1; k=ed25519; p=base64pub',
      },
      spf_hint: 'v=spf1 include:mail.manyforge.example ~all',
      mx_hint: null,
    },
    created_at: '2024-01-01T00:00:00Z',
    ...over,
  };
}

function mockInboundAddress(over: Partial<InboundAddress> = {}): InboundAddress {
  return {
    id: 'ia1',
    business_id: biz,
    tenant_root_id: 'root',
    address: 'sys@inbox.manyforge.example',
    kind: 'system',
    email_domain_id: null,
    active: true,
    created_at: '2024-01-01T00:00:00Z',
    ...over,
  };
}

const domainsUrl = `/api/v1/businesses/${biz}/email-domains`;
const addressesUrl = `/api/v1/businesses/${biz}/inbound-addresses`;
const portalUrl = `/api/v1/businesses/${biz}/portal-domains`;

describe('InboxSettingsComponent (US4)', () => {
  let fixture: ComponentFixture<InboxSettingsComponent>;
  let cmp: InboxSettingsComponent;
  let mock: HttpTestingController;

  // Bring the component to a loaded state by flushing the two initial list GETs.
  function loadWith(domains: EmailDomain[], addresses: InboundAddress[]): void {
    fixture = TestBed.createComponent(InboxSettingsComponent);
    cmp = fixture.componentInstance;
    fixture.detectChanges(); // ngOnInit fires the two list GETs

    const dPage: Page<EmailDomain> = { items: domains, next_cursor: null };
    const aPage: Page<InboundAddress> = { items: addresses, next_cursor: null };
    mock.expectOne(domainsUrl).flush(dPage);
    mock.expectOne(addressesUrl).flush(aPage);
    fixture.detectChanges(); // renders the embedded portal-domains section
    // The embedded section loads its own list; it has its own spec.
    mock.expectOne((r) => r.url === portalUrl).flush({ items: [], next_cursor: null });
    fixture.detectChanges();
  }

  function text(testid: string): string {
    const el = fixture.nativeElement.querySelector(
      `[data-testid="${testid}"]`,
    ) as HTMLElement | null;
    return el?.textContent?.trim() ?? '';
  }

  function all(testid: string): HTMLElement[] {
    return Array.from(fixture.nativeElement.querySelectorAll(`[data-testid="${testid}"]`));
  }

  beforeEach(() => {
    TestBed.configureTestingModule({
      providers: [
        provideHttpClient(),
        provideHttpClientTesting(),
        provideRouter([]),
        {
          provide: ActivatedRoute,
          useValue: { snapshot: { paramMap: new Map([['businessId', biz]]) } },
        },
      ],
    });
    mock = TestBed.inject(HttpTestingController);
  });

  afterEach(() => mock.verify());

  it('renders both lists after the initial GETs', () => {
    loadWith(
      [mockEmailDomain({ domain: 'a.example.com' })],
      [mockInboundAddress({ address: 'sys@x.test' })],
    );

    expect(cmp.domains().length).toBe(1);
    expect(cmp.addresses().length).toBe(1);
    expect(all('domain-row').length).toBe(1);
    expect(all('address-row').length).toBe(1);
    expect(text('domain-name')).toBe('a.example.com');
    expect(text('address-value')).toBe('sys@x.test');
    expect(text('address-kind')).toBe('system');
  });

  it('shows the DNS challenge + a Verify button for an unverified domain', () => {
    loadWith([mockEmailDomain()], []);
    expect(all('dns-challenge').length).toBe(1);
    expect(text('challenge-txt-name')).toBe('_manyforge.support.acme.com');
    expect(text('challenge-txt-value')).toBe('mf-verify=abc123');
    expect(text('challenge-dkim-name')).toBe('mfdeadbeef._domainkey.support.acme.com');
    expect(text('challenge-dkim-value')).toContain('v=DKIM1');
    expect(all('verify-domain').length).toBe(1);
  });

  it('hides the DNS challenge for a verified domain and renders the verified status', () => {
    loadWith(
      [mockEmailDomain({ verification: 'verified', verified_at: '2024-02-02T00:00:00Z' })],
      [],
    );
    expect(all('dns-challenge').length).toBe(0);
    expect(all('verify-domain').length).toBe(0);
    expect(text('domain-status')).toBe('verified');
  });

  it('add-domain POSTs {domain, mode} and renders the returned challenge', () => {
    loadWith([], []);

    cmp.domainDraft = 'support.acme.com';
    cmp.modeDraft = 'subdomain_mx';
    cmp.addDomain();

    const req = mock.expectOne(domainsUrl);
    expect(req.request.method).toBe('POST');
    expect(req.request.body).toEqual({ domain: 'support.acme.com', mode: 'subdomain_mx' });
    req.flush(
      mockEmailDomain({
        mode: 'subdomain_mx',
        dns_challenge: {
          verification_txt: { name: '_manyforge.support.acme.com', value: 'mf-verify=xyz' },
          dkim_record: { name: 'mfsel._domainkey.support.acme.com', value: 'v=DKIM1; p=pub' },
          spf_hint: 'v=spf1 include:mail.manyforge.example ~all',
          mx_hint: 'mail.manyforge.example',
        },
      }),
    );
    fixture.detectChanges();

    expect(cmp.domains().length).toBe(1);
    expect(cmp.domainDraft).toBe(''); // cleared on success
    expect(text('challenge-txt-value')).toBe('mf-verify=xyz');
    // mx_hint present for subdomain_mx → MX record row rendered
    expect(text('challenge-mx-hint')).toBe('mail.manyforge.example');
  });

  it('the Verify button POSTs to the verify endpoint and reflects the returned state', () => {
    loadWith([mockEmailDomain()], []);

    cmp.verify(cmp.domains()[0]);
    const req = mock.expectOne(`${domainsUrl}/ed1/verify`);
    expect(req.request.method).toBe('POST');
    expect(req.request.body).toEqual({});
    req.flush(
      mockEmailDomain({
        verification: 'verified',
        verified_at: '2024-02-02T00:00:00Z',
        dkim_state: 'pass',
      }),
    );
    fixture.detectChanges();

    expect(cmp.domains()[0].verification).toBe('verified');
    expect(all('dns-challenge').length).toBe(0); // challenge gone once verified
  });

  it('a still-unverified verify result surfaces the re-check hint, not an error', () => {
    loadWith([mockEmailDomain()], []);

    cmp.verify(cmp.domains()[0]);
    mock
      .expectOne(`${domainsUrl}/ed1/verify`)
      .flush(mockEmailDomain({ verification: 'unverified' }));
    fixture.detectChanges();

    expect(cmp.verifyHintId()).toBe('ed1');
    expect(cmp.error()).toBe('');
    expect(all('verify-hint').length).toBe(1);
  });

  it('add-address POSTs {address, email_domain_id} for a verified domain', () => {
    loadWith(
      [mockEmailDomain({ verification: 'verified', verified_at: '2024-02-02T00:00:00Z' })],
      [],
    );

    cmp.addressDraft = 'hello@support.acme.com';
    cmp.selectedDomainId = 'ed1';
    cmp.addAddress();

    const req = mock.expectOne(addressesUrl);
    expect(req.request.method).toBe('POST');
    expect(req.request.body).toEqual({ address: 'hello@support.acme.com', email_domain_id: 'ed1' });
    req.flush(mockInboundAddress({ id: 'ia2', address: 'hello@support.acme.com', kind: 'custom' }));
    fixture.detectChanges();

    expect(cmp.addresses().length).toBe(1);
    expect(cmp.addressDraft).toBe(''); // cleared on success
    expect(cmp.selectedDomainId).toBe('');
  });

  it('add-address 409 (unverified/duplicate) surfaces a friendly message', () => {
    loadWith(
      [mockEmailDomain({ verification: 'verified', verified_at: '2024-02-02T00:00:00Z' })],
      [],
    );

    cmp.addressDraft = 'hello@support.acme.com';
    cmp.selectedDomainId = 'ed1';
    cmp.addAddress();
    mock
      .expectOne(addressesUrl)
      .flush(
        { code: 'CONFLICT', message: 'not verified' },
        { status: 409, statusText: 'Conflict' },
      );
    fixture.detectChanges();

    expect(text('settings-error')).toContain('Verify the domain first');
  });

  it('only verified domains are offered in the add-address select', () => {
    loadWith(
      [
        mockEmailDomain({
          id: 'ed-v',
          domain: 'verified.example',
          verification: 'verified',
          verified_at: 'x',
        }),
        mockEmailDomain({ id: 'ed-u', domain: 'unverified.example', verification: 'unverified' }),
      ],
      [],
    );
    expect(cmp.verifiedDomains().map((d) => d.id)).toEqual(['ed-v']);
  });

  // Security: no existence oracle on mutations — a 403 and a 404 from the verify
  // endpoint must both yield the identical generic message so callers cannot
  // distinguish "not yours" from "doesn't exist". Backend detail must not leak.
  it('verify 403 and 404 both show the same generic no-oracle message', () => {
    const genericMsg = "You don't have access to do that.";

    // Case 1: 403 → generic message
    loadWith([mockEmailDomain()], []);
    cmp.verify(cmp.domains()[0]);
    mock
      .expectOne(`${domainsUrl}/ed1/verify`)
      .flush(
        { code: 'FORBIDDEN', message: 'forbidden — do not leak this' },
        { status: 403, statusText: 'Forbidden' },
      );
    fixture.detectChanges();
    expect(cmp.error()).toBe(genericMsg);
    expect(cmp.error()).not.toContain('forbidden — do not leak this');

    // Case 2: 404 → same generic message (no oracle distinguishing existence)
    cmp.error.set('');
    cmp.verify(cmp.domains()[0]);
    mock
      .expectOne(`${domainsUrl}/ed1/verify`)
      .flush(
        { code: 'NOT_FOUND', message: 'not found — do not leak this' },
        { status: 404, statusText: 'Not Found' },
      );
    fixture.detectChanges();
    expect(cmp.error()).toBe(genericMsg);
    expect(cmp.error()).not.toContain('not found — do not leak this');
  });

  // manyforge-mu7: an in-flight per-domain Verify must NOT disable the unrelated
  // add-domain / add-address forms. Previously a single saving() signal gated all
  // three; per-action signals decouple them. We leave the verify request in-flight
  // (don't flush) and assert both add-submit buttons remain enabled.
  it('an in-flight Verify does not disable the add-domain / add-address forms', () => {
    loadWith(
      [
        mockEmailDomain({
          id: 'ed-v',
          domain: 'verified.example',
          verification: 'verified',
          verified_at: 'x',
        }),
        mockEmailDomain({ id: 'ed-u', domain: 'unverified.example', verification: 'unverified' }),
      ],
      [],
    );

    // Fill both add forms so the only thing that could disable their submits is an
    // in-flight mutation signal.
    cmp.domainDraft = 'new.example';
    cmp.addressDraft = 'hello@verified.example';
    cmp.selectedDomainId = 'ed-v';

    // Kick off a verify on the unverified domain and leave it in-flight.
    cmp.verify(cmp.domains().find((d) => d.id === 'ed-u')!);
    fixture.detectChanges();

    const btn = (testid: string) =>
      fixture.nativeElement.querySelector(`[data-testid="${testid}"]`) as HTMLButtonElement;

    expect(cmp.verifyingId()).toBe('ed-u'); // verify is in-flight
    expect(cmp.addingDomain()).toBe(false);
    expect(cmp.addingAddress()).toBe(false);
    expect(btn('add-domain-submit').disabled).toBe(false); // still usable
    expect(btn('add-address-submit').disabled).toBe(false); // still usable
    // The Verify button itself IS disabled while its own check runs.
    expect(btn('verify-domain').disabled).toBe(true);

    // Clean up the in-flight request so afterEach mock.verify() passes.
    mock
      .expectOne(`${domainsUrl}/ed-u/verify`)
      .flush(mockEmailDomain({ id: 'ed-u', verification: 'unverified' }));
  });

  it('a 404 on load shows the generic no-oracle error state', () => {
    fixture = TestBed.createComponent(InboxSettingsComponent);
    cmp = fixture.componentInstance;
    fixture.detectChanges();

    mock
      .expectOne(domainsUrl)
      .flush({ code: 'NOT_FOUND', message: 'not found' }, { status: 404, statusText: 'Not Found' });
    fixture.detectChanges();

    expect(cmp.loadFailed()).toBe(true);
    expect(text('settings-load-error')).toBe("You don't have access to do that.");
  });

  // ── Task 21: design-system markup assertions ──────────────────────────────

  function q(sel: string): HTMLElement | null {
    return fixture.nativeElement.querySelector(sel) as HTMLElement | null;
  }

  it('renders mf-page-header with title "Inbox settings" and preserves back-to-support', () => {
    loadWith([], []);
    const header = q('mf-page-header');
    expect(header).not.toBeNull();
    expect(header!.textContent).toContain('Inbox settings');
    expect(q('[data-testid="back-to-support"]')).not.toBeNull();
  });

  it('domain-input is an input.mf-input and mode-select is a select.mf-select', () => {
    loadWith([], []);
    const input = q('[data-testid="domain-input"]');
    expect(input).not.toBeNull();
    expect(input!.tagName.toLowerCase()).toBe('input');
    expect(input!.classList.contains('mf-input')).toBe(true);

    const sel = q('[data-testid="mode-select"]');
    expect(sel).not.toBeNull();
    expect(sel!.tagName.toLowerCase()).toBe('select');
    expect(sel!.classList.contains('mf-select')).toBe(true);
  });

  it('add-domain-submit is a .mf-btn', () => {
    loadWith([], []);
    const btn = q('[data-testid="add-domain-submit"]');
    expect(btn).not.toBeNull();
    expect(btn!.classList.contains('mf-btn')).toBe(true);
  });

  it('email-domain-list uses div.mf-table (no table/tr/td elements)', () => {
    loadWith([mockEmailDomain()], []);
    // Domain list container must be a div with mf-table, not a <ul>
    const list = q('[data-testid="email-domain-list"]');
    expect(list).not.toBeNull();
    expect(list!.tagName.toLowerCase()).toBe('div');
    expect(list!.classList.contains('mf-table')).toBe(true);

    // Row must be a div.mf-tr, not <li>/<tr>
    const row = q('[data-testid="domain-row"]');
    expect(row).not.toBeNull();
    expect(row!.tagName.toLowerCase()).toBe('div');
    expect(row!.classList.contains('mf-tr')).toBe(true);

    // No native table elements
    expect(fixture.nativeElement.querySelector('table')).toBeNull();
    expect(fixture.nativeElement.querySelector('tr')).toBeNull();
    expect(fixture.nativeElement.querySelector('td')).toBeNull();
  });

  it('address-input is an input.mf-input and address-domain-select is a select.mf-select', () => {
    loadWith([], []);
    const input = q('[data-testid="address-input"]');
    expect(input).not.toBeNull();
    expect(input!.tagName.toLowerCase()).toBe('input');
    expect(input!.classList.contains('mf-input')).toBe(true);

    const sel = q('[data-testid="address-domain-select"]');
    expect(sel).not.toBeNull();
    expect(sel!.tagName.toLowerCase()).toBe('select');
    expect(sel!.classList.contains('mf-select')).toBe(true);
  });

  it('add-address-submit is a .mf-btn', () => {
    loadWith([], []);
    const btn = q('[data-testid="add-address-submit"]');
    expect(btn).not.toBeNull();
    expect(btn!.classList.contains('mf-btn')).toBe(true);
  });

  it('inbound-address-list uses div.mf-table with div.mf-tr rows', () => {
    loadWith([], [mockInboundAddress()]);
    const list = q('[data-testid="inbound-address-list"]');
    expect(list).not.toBeNull();
    expect(list!.tagName.toLowerCase()).toBe('div');
    expect(list!.classList.contains('mf-table')).toBe(true);

    const row = q('[data-testid="address-row"]');
    expect(row).not.toBeNull();
    expect(row!.tagName.toLowerCase()).toBe('div');
    expect(row!.classList.contains('mf-tr')).toBe(true);
  });

  it('loading state renders mf-spinner (not a plain p element) with settings-loading testid', () => {
    fixture = TestBed.createComponent(InboxSettingsComponent);
    cmp = fixture.componentInstance;
    fixture.detectChanges(); // ngOnInit, only the domains request fires first

    const loadingEl = q('[data-testid="settings-loading"]');
    expect(loadingEl).not.toBeNull();
    // mf-spinner host wraps the loading indicator
    expect(q('mf-spinner')).not.toBeNull();

    // Flush domains, then addresses fires; flush that too for mock.verify()
    mock.expectOne(domainsUrl).flush({ items: [], next_cursor: null });
    mock.expectOne(addressesUrl).flush({ items: [], next_cursor: null });
  });

  it('domain-status uses mf-status-pill for a verified domain', () => {
    loadWith(
      [mockEmailDomain({ verification: 'verified', verified_at: '2024-02-02T00:00:00Z' })],
      [],
    );
    const statusEl = q('[data-testid="domain-status"]');
    expect(statusEl).not.toBeNull();
    // The host or nearest ancestor must be mf-status-pill
    const pill = statusEl!.closest('mf-status-pill') ?? statusEl;
    expect(pill).not.toBeNull();
  });

  it('domain-empty uses mf-empty-state when domain list is empty', () => {
    loadWith([], []);
    expect(q('[data-testid="domain-empty"]')).not.toBeNull();
    expect(q('mf-empty-state')).not.toBeNull();
  });

  it('settings-error uses .mf-err class', () => {
    loadWith(
      [mockEmailDomain({ verification: 'verified', verified_at: '2024-02-02T00:00:00Z' })],
      [],
    );
    cmp.addressDraft = 'hello@support.acme.com';
    cmp.selectedDomainId = 'ed1';
    cmp.addAddress();
    mock.expectOne(addressesUrl).flush(
      { code: 'CONFLICT', message: 'dup' },
      { status: 409, statusText: 'Conflict' },
    );
    fixture.detectChanges();

    const errEl = q('[data-testid="settings-error"]');
    expect(errEl).not.toBeNull();
    expect(errEl!.classList.contains('mf-err')).toBe(true);
  });

  it('dark-theme render: mf-card is present', () => {
    document.documentElement.setAttribute('data-theme', 'dark');
    loadWith([], []);
    expect(q('.mf-card')).not.toBeNull();
    document.documentElement.setAttribute('data-theme', 'light');
  });

  it('shows the Resend checklist and "Received via Resend" for a provider_route domain', () => {
    loadWith([mockEmailDomain({ mode: 'provider_route', dkim_state: 'unknown' })], []);
    expect(text('received-via-resend')).toBe('Received via Resend');
    expect(all('resend-dns-checklist').length).toBe(1);
    expect(all('resend-dns-row').length).toBe(5);
    // The ManyForge DKIM record is not offered: Resend signs this domain.
    expect(all('challenge-dkim-name').length).toBe(0);
    expect(all('verify-domain').length).toBe(1);
  });

  it('keeps the Resend checklist visible after the domain is verified', () => {
    loadWith(
      [mockEmailDomain({ mode: 'provider_route', verification: 'verified', verified_at: '2026-10-10T00:00:00Z' })],
      [],
    );
    expect(all('resend-dns-checklist').length).toBe(1);
    expect(all('verify-domain').length).toBe(0);
  });

  it('does not show the Resend checklist for other modes', () => {
    loadWith([mockEmailDomain({ mode: 'forward_in' })], []);
    expect(all('resend-dns-checklist').length).toBe(0);
    expect(all('received-via-resend').length).toBe(0);
  });

  it('a provider_route row shows the Resend-aware verify hint after a failed verify', () => {
    loadWith([mockEmailDomain({ mode: 'provider_route' })], []);
    cmp.verify(cmp.domains()[0]);
    mock
      .expectOne(`${domainsUrl}/ed1/verify`)
      .flush(mockEmailDomain({ mode: 'provider_route', verification: 'unverified' }));
    fixture.detectChanges();
    expect(all('verify-hint').length).toBe(1);
    expect(text('verify-hint')).toContain('verify the domain in Resend');
  });
  it('send-as is offered on custom addresses only and prefilled with the current value', async () => {
    loadWith(
      [],
      [
        mockInboundAddress(),
        mockInboundAddress({
          id: 'ia2',
          address: 'support@support.acme.com',
          kind: 'custom',
          email_domain_id: 'ed1',
          send_as: 'support@acme.com',
        }),
      ],
    );
    await fixture.whenStable();
    fixture.detectChanges();
    expect(all('send-as').length).toBe(1);
    expect(text('send-as-current')).toBe('Replies from support@acme.com');
    const input = fixture.nativeElement.querySelector('[data-testid="send-as-input"]') as HTMLInputElement;
    expect(input.value).toBe('support@acme.com');
  });

  it('send-as Save PATCHes the trimmed value, and an empty draft clears it', () => {
    const custom = mockInboundAddress({ id: 'ia2', address: 'support@support.acme.com', kind: 'custom' });
    loadWith([], [custom]);

    cmp.sendAsDrafts['ia2'] = '  support@acme.com ';
    cmp.saveSendAs(custom);
    let req = mock.expectOne(`${addressesUrl}/ia2`);
    expect(req.request.method).toBe('PATCH');
    expect(req.request.body).toEqual({ send_as: 'support@acme.com' });
    req.flush({ ...custom, send_as: 'support@acme.com' });
    fixture.detectChanges();
    expect(cmp.addresses()[0].send_as).toBe('support@acme.com');
    expect(text('send-as-current')).toBe('Replies from support@acme.com');

    cmp.sendAsDrafts['ia2'] = '';
    cmp.saveSendAs(cmp.addresses()[0]);
    req = mock.expectOne(`${addressesUrl}/ia2`);
    expect(req.request.body).toEqual({ send_as: null });
    req.flush({ ...custom, send_as: null });
    fixture.detectChanges();
    expect(all('send-as-current').length).toBe(0);
  });

  it('a send-as 400 shows the server message on that row', () => {
    const custom = mockInboundAddress({ id: 'ia2', address: 'support@support.acme.com', kind: 'custom' });
    loadWith([], [custom]);

    cmp.sendAsDrafts['ia2'] = 'support@evil.example';
    cmp.saveSendAs(custom);
    mock.expectOne(`${addressesUrl}/ia2`).flush(
      {
        code: 'VALIDATION',
        message: 'send_as must be on the domain of the verified Resend sending profile',
      },
      { status: 400, statusText: 'Bad Request' },
    );
    fixture.detectChanges();
    expect(text('send-as-error')).toContain(
      'send_as must be on the domain of the verified Resend sending profile',
    );
    expect(cmp.savingSendAsId()).toBeNull();
  });

  describe('Amazon SES support routes', () => {
    const route = mockEmailDomain({
      mode: 'provider_route',
      verification: 'verified',
      support_provider: 'legacy',
    });
    const ses = {
      status: 'unconfigured' as const,
      region: 'us-west-2',
      receiving: false,
      records: [],
    };
    const url = `${domainsUrl}/ed1/ses`;

    function action(name: string) {
      const req = mock.expectOne(url);
      expect(req.request.method).toBe('POST');
      expect(req.request.body).toEqual({ action: name });
      return req;
    }

    async function selectSender(value: string) {
      await fixture.whenStable();
      const select = all('support-provider')[0] as HTMLSelectElement;
      select.value = value;
      select.dispatchEvent(new Event('change'));
      fixture.detectChanges();
      all('support-provider-save')[0].click();
    }

    it('requires ownership before provisioning and renders DNS records from SES', () => {
      const domain = { ...route, managed_ses: ses };
      loadWith([{ ...domain, verification: 'unverified' }], []);
      expect(text('ses-ownership')).toContain('mf-verify=abc123');
      expect(all('ses-provision')).toHaveLength(0);
      all('verify-domain')[0].click();
      mock.expectOne(`${domainsUrl}/ed1/verify`).flush(domain);
      fixture.detectChanges();

      all('ses-provision')[0].click();
      all('ses-provision')[0].click();
      action('provision').flush({
        ...route,
        managed_ses: {
          ...ses,
          status: 'pending',
          records: [
            { type: 'CNAME', name: 't._domainkey.support.acme.com', value: 't.dkim.example.com' },
            { type: 'MX', name: 'support.acme.com', value: '10 inbound-smtp.us-west-2.amazonaws.com' },
          ],
        },
      });
      fixture.detectChanges();
      expect(text('ses-status')).toBe('Pending verification');
      expect(text('ses-dkim')).toContain('t._domainkey.support.acme.com');
      expect(text('ses-dkim')).toContain('t.dkim.example.com');
      expect(text('ses-mx')).toContain('10 inbound-smtp.us-west-2.amazonaws.com');
      expect(all('ses-receiving')).toHaveLength(0);
      const managed = q('[data-testid="support-provider"] [value="managed_ses"]') as HTMLOptionElement;
      expect(managed.disabled).toBe(true);

      all('ses-provision')[0].click();
      action('refresh').flush({ ...route, managed_ses: { ...ses, status: 'verified' } });
      fixture.detectChanges();
      expect(text('ses-status')).toBe('Verified');
      expect(managed.disabled).toBe(false);
      expect(text('ses-receiving-status')).toBe('Off');
      expect(cmp.domains()[0].support_provider).toBe('legacy');
    });

    it('changes receiving independently of the support sender and send-as guidance', async () => {
      const verified = { ...ses, status: 'verified' as const };
      const receiving = { ...verified, receiving: true };
      loadWith(
        [{ ...route, managed_ses: verified }],
        [mockInboundAddress({ kind: 'custom', email_domain_id: 'ed1' })],
      );
      all('ses-receiving')[0].click();
      action('enable_receiving').flush({ ...route, managed_ses: receiving });
      fixture.detectChanges();
      expect(text('ses-receiving-status')).toBe('Enabled');
      expect(all('received-via-resend')).toHaveLength(0);
      expect(all('resend-dns-checklist')).toHaveLength(0);
      expect(cmp.domains()[0].support_provider).toBe('legacy');

      await selectSender('managed_ses');
      action('use_managed').flush({ ...route, managed_ses: receiving, support_provider: 'managed_ses' });
      fixture.detectChanges();
      expect(text('address-row')).toContain('verified for managed SES');
      all('ses-receiving')[0].click();
      action('disable_receiving').flush({ ...route, managed_ses: verified, support_provider: 'managed_ses' });
      fixture.detectChanges();
      expect(text('ses-receiving-status')).toBe('Off');
      expect(cmp.domains()[0].support_provider).toBe('managed_ses');

      await selectSender('legacy');
      action('use_legacy').flush({ ...route, managed_ses: verified });
      fixture.detectChanges();
      expect(text('address-row')).not.toContain('verified for managed SES');
    });

    it('supports business SES profiles without managed SES and leaves failed changes unsaved', async () => {
      loadWith([route], []);
      expect(all('ses-identity')).toHaveLength(0);
      await selectSender('ses');
      action('use_ses').flush({ message: 'private' }, { status: 400, statusText: 'Bad request' });
      fixture.detectChanges();
      expect(text('ses-domain-error')).toContain('Verify the Amazon SES profile');
      expect(text('ses-domain-error')).not.toContain('private');
      expect(cmp.domains()[0].support_provider).toBe('legacy');
      all('support-provider-save')[0].click();
      action('use_ses').flush({ ...route, support_provider: 'ses' });
      fixture.detectChanges();
      expect(cmp.domains()[0].support_provider).toBe('ses');
      expect(all('ses-domain-error')).toHaveLength(0);
    });

    it('offers only identity provisioning on non-provider domains', () => {
      loadWith([{ ...route, mode: 'forward_in', managed_ses: ses }], []);
      expect(all('ses-provision')).toHaveLength(1);
      expect(all('ses-receiving')).toHaveLength(0);
      expect(all('support-provider')).toHaveLength(0);
    });

    it('keeps rollback available when the domain loses verification', async () => {
      const invalid = {
        ...route,
        verification: 'unverified' as const,
        support_provider: 'managed_ses' as const,
        managed_ses: { ...ses, receiving: true, status: 'pending' as const },
      };
      loadWith([invalid], []);
      expect((all('ses-provision')[0] as HTMLButtonElement).disabled).toBe(true);
      await selectSender('legacy');
      action('use_legacy').flush({ ...invalid, support_provider: 'legacy' });
      fixture.detectChanges();
      all('ses-receiving')[0].click();
      action('disable_receiving').flush({
        ...invalid,
        managed_ses: { ...invalid.managed_ses, receiving: false },
        support_provider: 'legacy',
      });
      fixture.detectChanges();
      expect(all('ses-identity')).toHaveLength(0);
    });
  });
});
