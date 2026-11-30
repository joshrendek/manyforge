import { expect, Page, test } from '@playwright/test';

// as0 analytics: sites screen (embed tag) + dashboard (totals, chart, breakdowns).
//
// NOTE the sites screen lives at /analytics/sites, not /analytics. nk50 made the bare route the
// multi-site grid; site registration moved one level down. See e2e/analytics-overview.spec.ts.
//
// These codify the flow that was previously only verified by hand: register a site → copy the
// embed tag → see traffic. The embed tag assertion matters most — it is the one string a tenant
// physically copies into someone else's website, so a malformed one is a silent total failure.

const BIZ_ID = '11111111-1111-1111-1111-111111111111';
const DEST_BIZ_ID = '44444444-4444-4444-4444-444444444444';
const SITE_ID = '22222222-2222-2222-2222-222222222222';
const KEY = 'mfk_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA';

function dailySeries() {
  const start = Date.UTC(2026, 5, 26);
  return Array.from({ length: 30 }, (_, i) => ({
    date: new Date(start + i * 86_400_000).toISOString().slice(0, 10),
    pageviews: i === 28 ? 12 : i === 29 ? 30 : 0,
    visitors: i === 28 ? 4 : i === 29 ? 9 : 0,
  }));
}

const business = {
  id: BIZ_ID,
  parent_id: null,
  tenant_root_id: BIZ_ID,
  name: 'Acme',
  status: 'active',
  is_tenant_root: true,
};

const destinationBusiness = {
  id: DEST_BIZ_ID,
  parent_id: null,
  tenant_root_id: DEST_BIZ_ID,
  name: 'Acme Labs',
  status: 'active',
  is_tenant_root: true,
};

const clients = {
  clients: [
    {
      id: SITE_ID,
      business_id: BIZ_ID,
      tenant_root_id: BIZ_ID,
      kind: 'analytics',
      name: 'garden.gg',
      publishable_key: KEY,
      allowed_origins: ['https://garden.gg'],
      status: 'active',
      require_signature: false,
      has_secret: false,
      created_at: '2026-07-25T00:00:00Z',
      revoked_at: null,
      analytics_health: {
        status: 'never_seen',
        receiving_data: false,
        last_accepted_at: null,
        activity_data_as_of: '2026-07-25T00:00:00Z',
        data_as_of: '2026-07-25T00:00:00Z',
      },
    },
    {
      id: '33333333-3333-3333-3333-333333333333',
      business_id: BIZ_ID,
      tenant_root_id: BIZ_ID,
      kind: 'crash',
      name: 'iOS app',
      publishable_key: 'mfk_BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB',
      status: 'active',
      require_signature: false,
      has_secret: false,
      created_at: '2026-07-25T00:00:00Z',
      revoked_at: null,
    },
  ],
};

const summary = {
  from: '2026-06-26',
  to: '2026-07-25',
  data_as_of: '2026-07-25T23:59:30Z',
  pageviews: 42,
  visitors: 9,
  average_daily_visitors: 13 / 30,
  direct_pageviews: 30,
  direct_share: (30 / 42) * 100,
  comparison: {
    from: '2026-05-27',
    to: '2026-06-25',
    pageviews: 21,
    average_daily_visitors: 0.2,
    direct_pageviews: 15,
    direct_share: (15 / 21) * 100,
    pageviews_change_percent: 100,
    average_daily_visitors_change_percent: ((13 / 30 - 0.2) / 0.2) * 100,
    direct_share_change_percentage_points: 0,
  },
  series: dailySeries(),
  top_pages: [
    { path: '/', pageviews: 25, visitors: 8 },
    { path: '/pricing', pageviews: 17, visitors: 5 },
  ],
  top_referrers: [{ host: 'news.ycombinator.com', pageviews: 12, visitors: 6 }],
  breakdowns: {
    utm_source: [{ value: 'hn', pageviews: 12, visitors: 6 }],
    utm_medium: [],
    utm_campaign: [],
    device: [
      { value: 'desktop', pageviews: 30, visitors: 6 },
      { value: 'mobile', pageviews: 12, visitors: 3 },
    ],
    browser: [{ value: 'Chrome', pageviews: 42, visitors: 9 }],
    country: [],
  },
  property_breakdowns: [
    {
      rule_id: '55555555-5555-5555-5555-555555555555',
      event_name: 'grow_start',
      property_key: 'mode',
      label: 'Game mode',
      values: [
        { value: 'classic', events: 5, visitors: 4 },
        { value: 'timed', events: 2, visitors: 2 },
      ],
    },
  ],
};

async function installStack(page: Page, opts: { summary?: unknown } = {}) {
  await page.addInitScript(() => {
    localStorage.setItem('mf_access', 'test-access');
    localStorage.setItem('mf_refresh', 'test-refresh');
  });
  await page.route('**/api/v1/me', (route) =>
    route.fulfill({
      json: {
        id: 'u1',
        email: 'owner@manyforge.test',
        display_name: 'Owner',
        email_verified: true,
        status: 'active',
      },
    }),
  );
  // Broad fallback first: unmocked shell calls otherwise 401 and bounce the test to /login.
  await page.route('**/api/v1/**', (route) => route.fulfill({ json: {} }));
  await page.route('**/api/v1/businesses', (route) =>
    route.fulfill({ json: { items: [business, destinationBusiness] } }),
  );
  await page.route(`**/api/v1/businesses/${BIZ_ID}/telemetry/clients`, (route) =>
    route.fulfill({ json: clients }),
  );
  await page.route(`**/api/v1/businesses/${BIZ_ID}/analytics/summary**`, (route) =>
    route.fulfill({ json: opts.summary ?? summary }),
  );
  await page.route(`**/api/v1/businesses/${BIZ_ID}/analytics/sites/${SITE_ID}/acquisition**`, (route) =>
    route.fulfill({ json: { coverage_from: summary.to, series: [] } }),
  );
}

test('sites screen lists analytics sites and renders a complete embed tag', async ({ page }) => {
  await installStack(page);
  await page.goto('/analytics/sites');

  await expect(page.getByRole('heading', { name: 'Analytics sites' })).toBeVisible();

  // Crash clients belong to a different surface and must not appear here.
  await expect(page.getByTestId('site-row')).toHaveCount(1);
  await expect(page.getByTestId('site-name-cell')).toContainText('garden.gg');

  // The embed tag is the deliverable: it must be complete, contain the key, and be readable in
  // full rather than truncated — a tag the user cannot see entirely is one they cannot verify
  // before pasting it into their own site.
  const embed = page.getByTestId('site-embed');
  await expect(embed).toBeVisible();
  const tag = (await embed.textContent()) ?? '';
  expect(tag).toContain('<script');
  expect(tag).toContain('defer');
  expect(tag).toContain('/a.js');
  expect(tag).toContain(`data-key="${KEY}"`);
  expect(tag).toContain('</script>');

  await expect(page.getByTestId('site-status-cell')).toContainText('Never seen');
  await expect(page.getByTestId('site-install-checklist')).toContainText(
    'Visit or reload the site once',
  );
  await expect(page.getByTestId('site-allowed-origins')).toContainText('https://garden.gg');
});

test('replaces a site origin without rotating its embed key', async ({ page }) => {
  await installStack(page);
  let updateBody: unknown;
  await page.route(
    `**/api/v1/businesses/${BIZ_ID}/telemetry/clients/${SITE_ID}/allowed-origins`,
    async (route) => {
      updateBody = route.request().postDataJSON();
      await route.fulfill({
        json: { ...clients.clients[0], allowed_origins: ['https://www.garden.gg'] },
      });
    },
  );

  await page.goto('/analytics/sites');
  await page.getByTestId('site-manage-origins').click();
  await page.getByTestId('site-origin-input').fill('https://www.garden.gg');
  await page.getByTestId('site-origin-save').click();

  expect(updateBody).toEqual({ allowed_origins: ['https://www.garden.gg'] });
  await expect(page.getByTestId('site-allowed-origins')).toContainText('https://www.garden.gg');
  await expect(page.getByTestId('site-embed')).toContainText(KEY);
});

test('the properties editor allows 32 rules per site', async ({ page }) => {
  await installStack(page);
  const rules = Array.from({ length: 31 }, (_, i) => ({
    event_name: `event_${i}`,
    property_key: 'mode',
    label: 'Mode',
  }));
  await page.route(
    `**/api/v1/businesses/${BIZ_ID}/analytics/sites/${SITE_ID}/property-rules`,
    async (route) => {
      const saved: typeof rules =
        route.request().method() === 'PUT' ? route.request().postDataJSON().rules : rules;
      await route.fulfill({
        json: {
          rules: saved.map((rule, i) => ({
            ...rule,
            id: `rule-${i}`,
            enabled_at: '2026-07-25T00:00:00Z',
          })),
        },
      });
    },
  );

  await page.goto('/analytics/sites');
  await page.getByTestId('site-manage-properties').click();
  const panel = page.getByTestId('site-property-panel');
  await expect(panel.getByText('31/32', { exact: true })).toBeVisible();
  const add = panel.getByTestId('site-property-add');
  await add.click();
  const rows = panel.getByTestId('site-property-row');
  await expect(rows).toHaveCount(32);
  await expect(panel.getByText('32/32', { exact: true })).toBeVisible();
  await expect(add).toBeDisabled();
  const last = rows.last();
  const added = { event_name: 'event_31', property_key: 'platform', label: 'Platform' };
  await last.getByLabel('Event name').fill(added.event_name);
  await last.getByLabel('Property key').fill(added.property_key);
  await last.getByLabel('Dashboard label').fill(added.label);
  const [request] = await Promise.all([
    page.waitForRequest((request) =>
      request.method() === 'PUT' && request.url().endsWith('/property-rules'),
    ),
    panel.getByTestId('site-property-save').click(),
  ]);
  expect(request.postDataJSON()).toEqual({ rules: [...rules, added] });
});

test('installation check recovers a never-seen site after data arrives', async ({ page }) => {
  await installStack(page);
  let listCalls = 0;
  await page.route(`**/api/v1/businesses/${BIZ_ID}/telemetry/clients`, (route) => {
    listCalls += 1;
    const healthy = listCalls > 1;
    return route.fulfill({
      json: {
        clients: [
          {
            ...clients.clients[0],
            analytics_health: healthy
              ? {
                  status: 'healthy',
                  receiving_data: true,
                  last_accepted_at: '2026-07-25T00:02:00Z',
                  activity_data_as_of: '2026-07-25T00:02:30Z',
                  data_as_of: '2026-07-25T00:02:30Z',
                }
              : clients.clients[0].analytics_health,
          },
        ],
      },
    });
  });

  await page.goto('/analytics/sites');
  await expect(page.getByTestId('site-status-cell')).toContainText('Never seen');
  await page.getByTestId('site-check-installation').click();

  await expect(page.getByTestId('site-status-cell')).toContainText('Healthy');
  await expect(page.getByTestId('site-health-message')).toContainText('Data is arriving');
  await expect(page.getByTestId('site-install-checklist')).toHaveCount(0);
});

test('stale site health keeps setup recovery available', async ({ page }) => {
  await installStack(page);
  await page.route(`**/api/v1/businesses/${BIZ_ID}/telemetry/clients`, (route) =>
    route.fulfill({
      json: {
        clients: [
          {
            ...clients.clients[0],
            analytics_health: {
              ...clients.clients[0].analytics_health,
              status: 'stale',
              last_accepted_at: '2026-07-20T12:00:00Z',
            },
          },
        ],
      },
    }),
  );

  await page.goto('/analytics/sites');
  await expect(page.getByTestId('site-status-cell')).toContainText('Stale');
  await expect(page.getByTestId('site-health')).toContainText('2026-07-20T12:00:00Z');
  await expect(page.getByTestId('site-check-installation')).toBeVisible();
});

test('revoked sites stop advertising an embed tag', async ({ page }) => {
  await installStack(page);
  await page.route(`**/api/v1/businesses/${BIZ_ID}/telemetry/clients`, (route) =>
    route.fulfill({
      json: {
        clients: [{ ...clients.clients[0], status: 'revoked', revoked_at: '2026-07-25T01:00:00Z' }],
      },
    }),
  );
  await page.goto('/analytics/sites');

  await expect(page.getByTestId('site-row')).toHaveCount(1);
  await expect(page.getByTestId('site-status-cell')).toContainText('Revoked');
  // Pasting a revoked site's tag would collect nothing, so it must not be offered.
  await expect(page.getByTestId('site-embed')).toHaveCount(0);
  await expect(page.getByTestId('site-revoke')).toHaveCount(0);
});

test('moves a site by real clicks and rewrites its dashboard link to the destination', async ({
  page,
}) => {
  await installStack(page);
  await page.route(
    `**/api/v1/businesses/${BIZ_ID}/telemetry/clients/${SITE_ID}/move-targets`,
    (route) =>
      route.fulfill({
        json: {
          targets: [
            {
              id: DEST_BIZ_ID,
              tenant_root_id: DEST_BIZ_ID,
              name: destinationBusiness.name,
              is_tenant_root: true,
            },
          ],
        },
      }),
  );
  let moveBody: unknown;
  await page.route(
    `**/api/v1/businesses/${BIZ_ID}/telemetry/clients/${SITE_ID}/move`,
    async (route) => {
      moveBody = route.request().postDataJSON();
      await route.fulfill({
        json: {
          ...clients.clients[0],
          business_id: DEST_BIZ_ID,
          tenant_root_id: DEST_BIZ_ID,
        },
      });
    },
  );
  await page.route(`**/api/v1/businesses/${DEST_BIZ_ID}/telemetry/clients`, (route) =>
    route.fulfill({
      json: {
        clients: [
          {
            ...clients.clients[0],
            business_id: DEST_BIZ_ID,
            tenant_root_id: DEST_BIZ_ID,
          },
        ],
      },
    }),
  );

  await page.goto('/analytics/sites');
  await page.getByTestId('site-move').click();
  await expect(page.getByTestId('site-move-target')).toContainText('Acme Labs (master)');
  await page.getByTestId('site-move-target').selectOption(DEST_BIZ_ID);
  await expect(page.getByTestId('site-move-confirmation')).toContainText(
    'embed tag, publishable key, and complete analytics history will stay unchanged',
  );
  await page.getByTestId('site-move-confirm').click();

  expect(moveBody).toEqual({ target_business_id: DEST_BIZ_ID });
  await expect(page.getByTestId('business-select')).toHaveValue(DEST_BIZ_ID);
  await expect(page.getByTestId('site-name-cell').getByRole('link')).toHaveAttribute(
    'href',
    `/analytics/${DEST_BIZ_ID}/${SITE_ID}`,
  );
  await expect(page.getByTestId('site-embed')).toContainText(KEY);
});

test('dashboard renders totals, chart, top pages and referrers', async ({ page }) => {
  await installStack(page);
  await page.goto(`/analytics/${BIZ_ID}/${SITE_ID}`);

  await expect(page.getByTestId('stat-pageviews')).toHaveText('42');
  await expect(page.getByTestId('stat-visitors')).toHaveText('0.4');
  await expect(page.getByTestId('stat-direct')).toHaveText('71.4%');
  await expect(page.getByTestId('stat-pageviews-change')).toContainText('+100.0%');
  await expect(page.getByTestId('analytics-date-range')).toContainText(
    'Data current through 2026-07-25T23:59:30Z',
  );

  // One gap-accurate bar per requested day, with an accessible description and data table.
  const chart = page.getByTestId('analytics-chart');
  await expect(chart).toBeVisible();
  await expect(chart).toHaveAttribute('role', 'img');
  await expect(chart.locator('rect')).toHaveCount(30);
  await expect(page.getByTestId('analytics-date-range')).toContainText('2026-06-26 – 2026-07-25');
  await expect(page.getByTestId('daily-data-row')).toHaveCount(30);
  await expect(page.getByTestId('daily-data-row').nth(10)).toContainText('0');

  await page.getByTestId('chart-visitors').click();
  await expect(page.getByTestId('chart-visitors')).toHaveAttribute('aria-pressed', 'true');
  await expect(chart).toHaveAttribute('aria-label', /Daily visitors per day/);

  await expect(page.getByTestId('top-page-row')).toHaveCount(2);
  await expect(page.getByTestId('top-referrers')).toContainText('news.ycombinator.com');
});

// The visitor hash rotates daily by design, so no cross-day identifier exists and a deduplicated
// multi-day total cannot be computed. The label must not imply one — this is a correctness
// property of the privacy model, not a wording preference.
test('visitors uses a daily average and keeps peak-day context, never a window total', async ({
  page,
}) => {
  await installStack(page);
  await page.goto(`/analytics/${BIZ_ID}/${SITE_ID}`);

  await expect(page.getByTestId('analytics-stats')).toContainText('Average daily visitors');
  await expect(page.getByTestId('analytics-stats')).toContainText('Peak day: 9');
  await expect(page.getByTestId('analytics-stats')).not.toContainText('Unique visitors');
});

test('breakdown panels render only for dimensions that have data', async ({ page }) => {
  await installStack(page);
  await page.goto(`/analytics/${BIZ_ID}/${SITE_ID}`);

  await expect(page.getByTestId('breakdown-device')).toBeVisible();
  await expect(page.getByTestId('breakdown-browser')).toBeVisible();
  await expect(page.getByTestId('breakdown-utm_source')).toBeVisible();

  // Empty dimensions are returned by the API but must not become empty tables on screen.
  await expect(page.getByTestId('breakdown-utm_medium')).toHaveCount(0);
  await expect(page.getByTestId('breakdown-country')).toHaveCount(0);

  await expect(page.getByTestId('breakdown-device')).toContainText('desktop');
  await expect(page.getByTestId('breakdown-device')).toContainText('mobile');
});

test('governed property panels use configured labels and event counts', async ({ page }) => {
  await installStack(page);
  await page.goto(`/analytics/${BIZ_ID}/${SITE_ID}`);

  const property = page.getByTestId('property-breakdown');
  await expect(property).toHaveCount(1);
  await expect(property).toHaveAttribute(
    'aria-labelledby',
    'property-label-55555555-5555-5555-5555-555555555555',
  );
  await expect(page.locator('#property-label-55555555-5555-5555-5555-555555555555')).toHaveText(
    'Game mode',
  );
  await expect(property).toContainText('classic');
  await expect(property).toContainText('5');
  await expect(property).toContainText('Events');
  await expect(property).not.toContainText('Pageviews');
});

// With traffic but no country data, report the neutral state without guessing whether the cause
// is historical traffic, an absent/unsupported edge value, or deployment configuration.
test('explains a missing country breakdown instead of showing nothing', async ({ page }) => {
  await installStack(page);
  await page.goto(`/analytics/${BIZ_ID}/${SITE_ID}`);

  await expect(page.getByTestId('country-status')).toHaveAttribute('role', 'status');
  await expect(page.getByTestId('country-unavailable')).toBeVisible();
  await expect(page.getByTestId('country-unavailable')).toContainText(
    'trusted edge supplies a supported country',
  );
});

test('a site with no traffic yet points back at the embed tag', async ({ page }) => {
  await installStack(page, {
    summary: {
      ...summary,
      pageviews: 0,
      visitors: 0,
      average_daily_visitors: 0,
      direct_pageviews: 0,
      direct_share: 0,
      series: summary.series.map((point) => ({ ...point, pageviews: 0, visitors: 0 })),
      top_pages: [],
      top_referrers: [],
      breakdowns: {
        utm_source: [],
        utm_medium: [],
        utm_campaign: [],
        device: [],
        browser: [],
        country: [],
      },
    },
  });
  await page.goto(`/analytics/${BIZ_ID}/${SITE_ID}`);

  await expect(page.getByTestId('analytics-empty')).toBeVisible();
  await expect(page.getByTestId('analytics-empty')).toContainText('embed tag');
  // No traffic means no basis for the country hint either — that would be two confusing messages.
  await expect(page.getByTestId('country-status')).toHaveAttribute('role', 'status');
  await expect(page.getByTestId('country-unavailable')).toHaveCount(0);
});

test('changing the range refetches', async ({ page }) => {
  await installStack(page);
  await page.goto(`/analytics/${BIZ_ID}/${SITE_ID}`);
  await expect(page.getByTestId('stat-pageviews')).toHaveText('42');

  const request = page.waitForRequest((r) => r.url().includes('days=7'));
  await page.getByTestId('range-select').selectOption('7');
  await request;
});

test('acquisition shows landing referrers, channel counts and attributed signup visits', async ({ page }) => {
  await installStack(page);
  const base = `**/api/v1/businesses/${BIZ_ID}/analytics/sites/${SITE_ID}/acquisition**`;
  await page.route(base, (route) => {
    const selected = new URL(route.request().url()).searchParams.get('event_name') ?? '';
    return route.fulfill({
      json: {
        from: '2026-06-26',
        to: '2026-07-25',
        timezone: 'UTC',
        coverage_from: '2026-07-23',
        data_as_of: '2026-07-25T23:59:30Z',
        visits: 6,
        series: [{ date: '2026-07-25', visits: 6 }],
        landing_count: 2,
        landing_pages: [
          {
            path: '/install',
            visits: 4,
            matched_visits: selected ? 2 : 0,
            referrer_count: 1,
            referrers: [{ host: 'google.com', visits: 4, matched_visits: selected ? 2 : 0 }],
          },
          {
            path: '/docs',
            visits: 2,
            matched_visits: 0,
            referrer_count: 1,
            referrers: [{ host: 'chatgpt.com', visits: 2, matched_visits: 0 }],
          },
        ],
        channels: [
          { channel: 'organic_search', visits: 4, visitors: 4, matched_visits: selected ? 2 : 0 },
          { channel: 'ai_assistant', visits: 2, visitors: 2, matched_visits: 0 },
        ],
        event_names: ['signup_created'],
        event_name: selected,
        matched_visits: selected ? 2 : 0,
        matched_events: selected ? 3 : 0,
        unmatched_events: selected ? 1 : 0,
      },
    });
  });
  await page.goto(`/analytics/${BIZ_ID}/${SITE_ID}`);
  const report = page.getByRole('region', { name: 'Acquisition' });
  await expect(report.getByRole('img', { name: 'Daily visits in UTC' })).toBeVisible();
  const landing = report.getByRole('table', { name: 'Landing pages', exact: true });
  await expect(landing.getByText('/install', { exact: true })).toBeVisible();
  await landing.getByText('/install', { exact: true }).click();
  const referrers = landing.getByRole('table', { name: 'Entry referrers for /install' });
  await expect(referrers.getByRole('cell', { name: 'google.com' })).toBeVisible();
  const channels = report.getByRole('table', { name: 'Channels', exact: true });
  await expect(channels.getByRole('row', { name: 'Organic search 4 4', exact: true })).toBeVisible();
  await expect(channels.getByRole('row', { name: 'AI assistant 2 2', exact: true })).toBeVisible();

  await report.getByLabel('Attributed event').selectOption('signup_created');
  await expect(report.getByTestId('acquisition-matched')).toContainText('2 visits fired signup_created');
  await expect(report.getByTestId('acquisition-matched')).toContainText('1 unattributed events');
  await expect(channels.getByRole('row', { name: 'Organic search 4 4 2', exact: true })).toBeVisible();
  await expect(referrers.getByRole('row', { name: 'google.com 4 2', exact: true })).toBeVisible();
});

test('acquisition distinguishes unavailable coverage from a measured zero', async ({ page }) => {
  await installStack(page);
  const base = `**/api/v1/businesses/${BIZ_ID}/analytics/sites/${SITE_ID}/acquisition**`;
  const report = {
    from: '2026-06-26', to: '2026-07-25', timezone: 'UTC', coverage_from: '2026-07-25',
    data_as_of: null, visits: 0, series: [], landing_count: 0, landing_pages: [], channels: [],
    event_names: [], event_name: '', matched_visits: 0, matched_events: 0, unmatched_events: 0,
  };
  await page.route(base, (route) => route.fulfill({ json: report }));
  await page.goto(`/analytics/${BIZ_ID}/${SITE_ID}`);
  await expect(page.getByText('Acquisition coverage starts 2026-07-25 (UTC).')).toBeVisible();
  await page.route(base, (route) => route.fulfill({
    json: { ...report, data_as_of: '2026-07-25T23:59:30Z', series: [{ date: '2026-07-25', visits: 0 }] },
  }));
  await page.getByTestId('range-select').selectOption({ label: 'Last 7 days' });
  await expect(page.getByText('No visits in the measured period.')).toBeVisible();
});

test('server forwarding displays a signing secret once and can disable it', async ({ page }) => {
  await installStack(page);
  let enabled = false;
  const secret = 'mfs_test_fixture_only';
  await page.route(`**/api/v1/businesses/${BIZ_ID}/analytics/sites/${SITE_ID}/signing-secret`, (route) => {
    const method = route.request().method();
    if (method === 'POST') {
      enabled = true;
      return route.fulfill({ json: { enabled, secret } });
    }
    if (method === 'DELETE') enabled = false;
    return route.fulfill({ json: { enabled } });
  });
  await page.goto('/analytics/sites');
  const showSigning = page.getByRole('button', { name: 'Server forwarding' });
  await showSigning.click();
  await page.getByRole('button', { name: 'Enable forwarding' }).click();
  await expect(page.getByTestId('browser-signing-secret')).toHaveText(secret);
  await showSigning.click();
  await showSigning.click();
  await expect(page.getByTestId('browser-signing-status')).toHaveText('Enabled');
  await expect(page.getByTestId('browser-signing-secret')).toHaveCount(0);
  await page.getByRole('button', { name: 'Disable forwarding' }).click();
  await page.getByRole('button', { name: 'Confirm disable' }).click();
  await expect(page.getByTestId('browser-signing-status')).toHaveText('Disabled');
});
