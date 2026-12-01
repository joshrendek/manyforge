# Spec 020 — Search acquisition and same-day conversions

Status — Proposed for owner review

Epic — `manyforge-hu5a`

## Problem and outcomes

A site operator needs to know which page search traffic landed on, which visits led to signup or
a first agent install, and how those results vary by country and source. On sysward.com, answering
this required Search Console and the site's own database. The US generated about 9,200 impressions
and 36 clicks in 28 days, mostly from brand searches, while India generated more clicks from about
a third of the impressions.

- A site operator can identify each landing path's referrer hosts and compare acquisition channels.
- A backend integrator can forward a signup or first-install event on the existing site's key and
  have it attributed to the same UTC visitor-day when the browser visit is observable.
- An analyst can compare visits, goal conversions and conversion rates for matching country,
  channel and landing-path segments. An ordered signup-to-install view uses the same cohort.
- With Search Console connected, an analyst can compare clicks and impressions by landing page and
  country, see brand and non-brand query data, and find high-impression queries in positions 4–20.

## Verified baseline

| Area | Current behavior |
| --- | --- |
| Embed and collector | `internal/analytics/snippet.go` sends pageviews on load, `pushState` and `popstate` when the path changes. It sends path, external referrer host and three UTM fields. Custom events use `window.mf`. The snippet has no persistent browser storage and honors DNT. `POST /a/e` is rate-limited per resolved IP and always returns 204. Exact Origins are enforced for configured sites. Migrated sites can have an empty, unrestricted allowlist. Country depends on deployment opt-in and trusted Cloudflare forwarding. |
| Daily visitor | Browser collection hashes the daily salt, site client ID, resolved IP string and UA, truncating SHA-256 to 16 bytes. IP and UA are transient. Browser bot flags are stored, and human reports exclude flagged events. Raw events and daily salts age out after about 90 days. |
| Telemetry ingest | The deployed path is `POST /api/v1/telemetry/ingest/{key}`. Signed requests are required for clients configured for signing, while legacy unsigned analytics clients exist. Migration 0148 already accepts signed route-template pageviews with a transient random tab UUID, deriving a separate daily hash. Generic telemetry events have no visitor hash. Both forms leave the browser visit unlinked. |
| Properties | Migration 0122 prohibits sensitive property keys and enforces an allowlist for browser custom events. Generic telemetry still stores its existing free-form props. Signed route-template pageviews strip props. The new linked-event form will forbid props. |
| Reports and provisioning | The dashboard offers 7, 30 and 90 days. The existing UTC summary API accepts any integer from 1 through 366 and reports comparisons and freshness. It reads single-dimension rollups, including custom-event property breakdowns, with an additional site activity rollup for setup health. Several Origins per site already work. The Analytics UI creates sites without signing secrets. |

Sources in the repository include `internal/analytics/{collect,enrich,read,handler,snippet}.go`,
`internal/telemetry/{client,public,signature}.go`, migrations 0105, 0106, 0121, 0122, 0123, 0148 and
0158, and `docs/runbooks/analytics-rollups.md`.

## Phase 1 — Landing pages, channels and signed browser attribution (items 1, 2, 4)

### Visit and acquisition rules

One visit is the earliest eligible browser pageview for a site and visitor hash on a UTC day,
ordered by server-recorded occurrence time, then ingestion time and event ID. Eligible here means
an automatic browser pageview with a browser-derived hash and `is_bot = false`. Store the entry
path, normalized referrer host, entry country and channel in the rollup computation. Later
browser and linked server events inherit these fields by joining the visit during rollup. The
first hit after midnight can start another visit, including when it is the next pageview on an
already open site. A custom event alone creates no visit.

Joining during rollup avoids writes and lock contention on a visitor row at request time. A
recomputed site/day bucket can handle a browser beacon or backend event that commits late.
Attribute events with an occurrence time on the same UTC day and at or after the chosen entry.
Exclude flagged events and leave events with no qualifying browser entry unattributed. Use
arrival timestamps for the watermark and occurrence timestamps for ordering. Late network
delivery can reverse browser/server occurrence ordering because the snippet pageview uses server
time. The backend contract therefore treats that case as unattributed.

Use explicit event provenance on new rows for browser collect, linked server custom events and
legacy ingestion paths. Signed tab pageviews and generic telemetry stay in their existing
reporting surfaces. Their hashes and timestamps never participate in browser visit attribution.
Existing summary requests without new filters retain their current metric population.

### Channel classification

Use one embedded, reviewed data file under `internal/analytics` for host rules and recognized UTM
vocabulary, with table-driven tests. Normalize case, ports in URLs, optional leading `www.` and
trailing DNS dots. Match exact hosts, explicitly allowed subdomains using a DNS-label boundary,
and explicitly enumerated regional search domains. Match specific AI hosts before broader search
domains so `gemini.google.com` is independent of Google Search. Include `chatgpt.com`,
`perplexity.ai`, `gemini.google.com`, `copilot.microsoft.com` and `claude.ai` in the initial file.
Preserve the existing suppression of same-host referrers. Source names come from the reported
referrer host and UTM fields. The grouped channel does not replace them.

| Order | Channel | Rule |
| --- | --- | --- |
| 1 | `paid` | Recognized paid medium such as `cpc`, `ppc`, `paid`, `paid_search` or `paid_social` |
| 2 | `ai_assistant` | Known AI host or recognized AI UTM tag |
| 3 | `organic_search` | Known search host or recognized organic-search UTM tag |
| 4 | `social` | Known social host or recognized social UTM tag |
| 5 | `referral` | Other valid external host or nonempty campaign evidence with an unrecognized classification |
| 6 | `direct` | No external referrer or campaign evidence |

Persist the channel on browser pageviews as they are accepted. Rollups use the winning entry row's
stored value so a rule change applies to subsequent pageviews. Mark absent country explicitly as
Unknown and missing referrer as No referrer. Direct represents missing acquisition evidence.
Display Visits and Daily visitors by channel. The two figures are equal by definition in browser
acquisition reports because there is one visit per site and visitor-day. Summing days does not
produce a count of distinct people across the range.

### Data model, migration and worker

- Add nullable provenance and acquisition channel fields to partitioned `analytics_event`, with
  constraints on new writes. Use the existing ingest and occurrence indexes with UTC partition
  pruning to avoid scanning retained partitions during migration. Link by site, tenant root, business, UTC date and visitor hash internally. Persist
  no visitor hash in reporting tables or API responses.
- Add `analytics_acquisition_daily`, keyed by owner, site, UTC date, landing path, entry referrer,
  entry country and channel, with a visit count. Leaf cells are additive for visit totals because
  each visitor-day appears in exactly one cell. Add a daily custom-event breakdown by name and
  the same dimensions, with matched event hits, matched visitor-days, and a site-level unmatched
  count by event name. This gives phase 1 an observable signup count before goal setup. Apply the
  existing top-value limit and report coverage for capped results. The worker resolves the join
  before aggregating. Events share the winning entry dimensions in the worker's query, with no duplication of those
  strings on every stored event.
- Use existing rollup state, advisory-lock and independent transaction conventions. Discover
  changed owner/site/day buckets by `ingested_at`, take a consistent snapshot, and atomically
  replace completed buckets and advance the watermark. Retry with the existing lag and overlap.
  Bound bucket batches during catch-up and expose watermark lag and stage errors. A sweep
  returns the same counts on retry. The read API uses a consistent snapshot of report data and its
  watermark. The open UTC day is provisional.
- Use paired numbered up/down migrations and preserve legacy function entry points during rolling
  deploy. Start new acquisition coverage on the first complete UTC day after all collectors emit
  provenance and channel. Present coverage explicitly. Older aggregate rows lack entry evidence,
  and historical raw rows lack authoritative provenance/channel, so leave them outside the new
  reports. Keep new reports within 90 days. Verify up/down and deploy order on
  populated data.
- Extend analytics-site move and tenant merge behavior for new tables, goal config and worker
  buckets. Preserve ownership and fact history atomically for supported moves, serialize with
  writers and workers using the repository's lock ordering, and test that the old owner loses
  access immediately. SQL functions resolve the effective owner under lock and use explicit
  privileges and fixed search paths. Operational dashboards use low-cardinality metrics.

### Signed-ingest contract for a site backend

This proposed contract extends an analytics event on the existing route. Deployments must issue
a dedicated `mfs_` secret for the same analytics client used by the browser snippet. Add a
`telemetry.write`-gated enable/rotate/revoke flow for existing sites. Store the secret sealed
with a credential version and return the plaintext once, then expose signing status only. Keep
the existing public `mfk_` key and separate legacy unsigned and mandatory-signature modes.
Recheck the linked credential version under the client lock so rotation, revocation or a change
of owning business cuts off prior credentials. The destination business can issue a new secret.

```http
POST /api/v1/telemetry/ingest/{mfk_key}
Content-Type: application/json
X-Telemetry-Signature: t=<unix-seconds>,v1=<hex-hmac-sha256>
```

```json
{
  "analytics": [
    {
      "name": "signup_created",
      "occurred_at": "2026-11-29T17:21:35Z",
      "browser_context": {
        "ip": "192.0.2.1",
        "user_agent": "Mozilla/5.0 (example browser UA)"
      }
    }
  ]
}
```

- Sign the exact bytes `<t>.POST.<request-target>.<body>` with the full `mfs_` string, including
  its prefix. Use the full target, including `/api/v1`, the key and any query string. Signature
  clock tolerance remains 300 seconds. Use HTTPS and the original browser's end-user IP from
  the embedding site's trusted edge and the actual UA header value as observed there. The
  sender honors browser DNT and its analytics opt-out when capturing and forwarding context. Omit
  the linked event if the sender lacks the original browser context or knows the visitor opted out.
- The presence of `browser_context` selects the new signed custom-event form, including if its
  value is invalid. Require verified HMAC for this form even when generic ingest is unsigned.
  Use separate linked-only batches signed with the dedicated secret. A mixed batch is invalid.
  Use the existing bounded custom-event name rules. Reject reserved `pageview`, `path`,
  `session_id` and any `props` in this form. Require both context values. Validate one bare IPv4
  or IPv6 literal (maximum 45 bytes, no zone, port, CIDR or address list) and a nonempty
  well-formed UA (maximum 1,024 bytes, no control characters). Preserve accepted UA bytes
  verbatim. Reject malformed event context and unknown fields inside it with fixed outcomes.
  Keep the 256 KiB body cap, 1,000-event batch cap and existing sender-IP/site rate limits.
  Forwarded end-user IPs do not feed the rate-limiter key space, country enrichment or logs.
- Browser and signed ingest share a private SQL helper and the existing daily salt storage.
  Canonicalize both IPs the same way, including mapped IPv4, before applying the existing
  SHA-256 input formula. Coordinate activation with the first reported UTC day so a
  normalization change does not split visible visits. Use a single database clock snapshot for
  each writer's day and the browser occurrence timestamp. Require signed linked occurrence to be
  on the receiving UTC day. Clamp same-day timestamps up to five minutes ahead to receipt.
  Drop timestamps farther in the future and events outside the receiving UTC day, including
  retries across UTC midnight.
  This path never uses yesterday's salt or stores a historical visitor association. Browser and
  signed writers hash the same UA bytes and share bot classification. Signed events inherit
  entry country from the browser visit when available.
- Read and authenticate the capped body first. Send the validated context to the hash boundary
  using separate parameter bindings alongside sanitized event fields. Persist only the resulting
  digest and the allowed event fields. Keep raw values and the original request body out of
  stored JSON, events, audit entries, queues, metrics, span attributes and error messages.
  Verify edge, application, driver and database statement/error logging omit parameter values
  for both collection paths, including on insert failure. Restrict direct calls to signed
  database functions to the trusted application role and remove public execution grants.
- Keep the existing response envelope. A valid request returns `202 {"accepted":n,"dropped":m}`.
  Accepted means stored. A later eligible visit match is reported separately. Invalid linked
  events on an authenticated, otherwise valid batch contribute to dropped, with no downgrade
  to a generic event. Return the existing uniform 401 for an unknown/revoked key or a linked
  request that fails signature verification, including an absent signature. Preserve 400 for
  malformed, mixed or oversized batches by event count, 413 for oversized bodies and 429 on rate
  limits. All validation failures use fixed errors or counters without caller-supplied values.
- A valid signature can be replayed inside its time window. Rate limits bound write volume
  and goal counts deduplicate per visitor-day. Event occurrence counts can include resubmissions.
  Send only after the business action commits, and handle ambiguous retries accordingly. A
  leaked secret can fabricate events within its own site. Rotate or disable the site's secret
  to cut off that path. Match/coverage counts distinguish accepted and attributed events without
  exposing individual visits.

Signup needs a browser entry on the same client and UTC day. If a first-install request comes
from an agent process, the agent's own IP and UA cannot identify the browser. The site may forward
a first install only if it already has the original browser context for the same day and honors
its opt-out. An install on a later day cannot be attributed to that signup in ManyForge.

## Phase 2 — Goals and cross-dimension reporting (items 3 and 5)

### Goals and funnel

A goal is a display name and a matcher for a normalized custom event name or exact normalized
browser pageview path. Give it a site-scoped immutable matcher, stable ID and `enabled_at`.
Match events from enablement through archival, leaving earlier data untouched. Rename the display
label or archive the definition. A matcher edit creates a new definition. Bound active goals per
site (proposed 20), and use transactional limits and row-scoped authorization.

A conversion is one eligible visitor-day with one or more matching events. The goal numerator
deduplicates repeated hits, source overlaps and retries within the visitor-day. When two goals
are configured as funnel steps, count step two if a matching hit follows the earliest step-one
hit, even when an earlier step-two hit also exists. Count same-day
entry visits, visits completing step one, and visits completing the ordered pair. Divide by
eligible visits in the same reporting slice for each entry-to-step rate. Divide by step-one
visits for step-one-to-step-two rate. Zero denominators produce null rates. Use entry timestamps within the measured coverage and applicable goal activation windows for
the denominator. A visit that starts before a goal is enabled contributes to neither count,
even if a matching hit happens later that day. Mark today's values provisional until the day's bucket
settles. Show unavailable coverage for ranges predating a goal.

Add `analytics_goal` for setup and `analytics_goal_daily` for additive daily conversion counts
and eligible denominators keyed by goal and acquisition dimensions. Support an optional ordered
pair via configured funnel steps and a daily aggregate for those steps, using the same dimensions.
Use the acquisition rollup snapshot for goal inputs and update freshness only once the combined
view has committed. Changes to configuration mark any affected retained buckets dirty. Keep
unattributed events out of goal conversions and expose a count of unmatched events for diagnosis.

### Query and rollup decision

Recommend wider rollups. The exact daily acquisition filter grain is entry country, entry channel
and landing path. It supports intersecting all three with AND semantics, and Page by country
uses viewed path with the selected visit's entry country. Put separate daily facts behind each
filterable summary or breakdown under this grain. Use separate daily projections for time series, pages, referrers, campaign, device, browser,
country, event and approved properties. Count distinct visitor-days at the full entry filter grain and for each reported value.
A visitor-day belongs to exactly one entry tuple, so dropping entry dimensions can sum
disjoint cells within a UTC day and one reported value. This stores one projection per
observed tuple and eliminates the eight redundant filter projections. Record site totals
separately because a visitor can view several pages or fire several different events.
Filtered comparison uses the same filters and reports any missing prior-window coverage.

The tradeoff is additional worker CPU and write/storage proportional to observed site-day filter
tuples and breakdown values. Catch up one retained UTC day at a time before following the
live ingestion watermark. The existing top-value limits protect response size. Compute exact eligible totals
before ranking, and report coverage for any capped breakdown. Measure rows/day, bytes/day,
worker duration and lag, plus 7/30/90-day p50/p95 latency on skewed, high-cardinality fixtures
before releasing. Use scope, indexed range keys, bounded result sizes and query timeouts. Preserve
previous successful data on temporary failures. Performance testing should include the existing
design volume of about 1 million events/day and a hot-site 90-day fixture.

The alternative is an owner/site-scoped raw-event query across at most 90 days using partition
pruning, timeouts and result limits. It writes fewer aggregates and makes new breakdowns easier.
Each interactive request pays for the scan, first-page selection, join and distinct grouping,
including for repeated identical filters. At the existing design volume the platform-wide window
can contain around 90 million rows, with cost per request dependent on that site's share and
index selectivity. Recommend retaining the existing rollup-backed requirement from
`manyforge-hu5a.6`; approve the write cost or choose raw reads before implementation.

### Read and settings API

All routes listed here use the `/api/v1/businesses/{businessID}/analytics` prefix. Use
`telemetry.read` for authorized reads, `telemetry.write` for configuration and
`WithPrincipal` plus explicit site/business predicates for each read and mutation. Foreign,
unknown and malformed site IDs return the same 404. Apply this rule to resource lookups,
writes, exports and any worker output exposed to users. Use typed inputs and parameterized SQL.
Document schemas in `api/openapi.yaml` and update SDK surfaces according to repository checks.

| Route | Contract |
| --- | --- |
| `GET /sites/{siteID}/acquisition` | Optional `days` (1–90). Return `from`, `to`, `timezone`, `coverage_from`, `data_as_of`, totals, daily visit series, landing pages, landing page by referrer and channels. An optional custom event name returns its matched visitor-day counts by landing page and channel. Include dimensions and counts in each row, and use bounded rows with stable ordering. Phase 2 adds the shared filters. |
| `POST /sites/{siteID}/signing-secret`, `DELETE /sites/{siteID}/signing-secret` | Enable or rotate a site's signing secret, returning the plaintext only on successful issuance. Delete disables browser-linked forwarding. Existing signed tab pageviews and ordinary telemetry use their existing signing configuration. |
| `GET /sites/{siteID}/goals`, `POST /sites/{siteID}/goals`, `PATCH /sites/{siteID}/goals/{goalID}` | List, create, rename or archive goal definitions. Return kind, matcher, display name, activation and archival times. Write the ordered step pair under site-owned settings. |
| `GET /sites/{siteID}/conversions` | Shared date and acquisition filters, plus a site-scoped `goal_id` or the configured funnel. Return visits, converted visits, rates, trend and breakdowns by landing page and channel, with eligible coverage and freshness. |
| `GET /summary?client_id={siteID}` | Add optional `country`, `channel` and `landing_path`. Filter totals, trends, comparisons and breakdowns consistently. Add Page by country to the per-site dashboard. When filtered, label the population as attributable browser visits and events. The cross-business overview continues to summarize readable sites. |

Validate filter enums, bounded normalized paths, day limits and missing-value selection. A
literal URL value represents each filter in the web app. Use empty arrays for measured periods
with no matching rows and explicit coverage for periods that could not be measured. Preserve
the existing unfiltered summary and public collection contracts.

### Dashboard

Reuse the Angular site dashboard and Analytics settings. Add an Acquisition section with
landing pages, expandable referrer rows and a channel table. Show counts and a trend. Allow
selecting a tracked custom event to see the attributed visitor-day count in each table. Label UTC,
show freshness and coverage, and give different messages for missing coverage and measured zero
traffic. In site settings, add server forwarding setup with a copy-once key and status.

Add Goals settings and a Conversions view with goal selection, optional ordered steps, totals
and breakdowns by channel and landing page. Add URL-backed country/channel/landing filters to
the site dashboard, including clear/reset and Page by country. Filter the visible time series and
tables together. Keep API empty/error/loading states distinct and retain the last successful view
during load failures.

## Items 6–10

| Item | Plan and verification |
| --- | --- |
| 6. Search Console | Connect a single verified domain or URL-prefix property per site using read-only access. Store a sealed credential reference with business/site scope, property and connector status. Enforce scope in import jobs and UI, keep credentials out of responses/logs, seal with tenant/site-bound context, and disconnect/revoke them independently. Require reauthorization and stop the job on tenant-root transfer. Import finalized Google Web Search rows by Pacific day with bounded retries, paginated requests, idempotent per-day replacement and visible import coverage. Store page/country totals separately from query/page/country rows because query rows can be hidden or truncated. Normalize page URLs and map country codes to the site reports. Compare Google impressions/clicks and ManyForge Google organic visits/conversions at aggregate page/country grain. Derive a Pacific landing-day projection from timestamped entries before aggregating while still using UTC visitor-days for eligibility. Use hostname coverage for multi-host mapping. Show unknown URL matches, differing coverage and referral/collection limitations. Keep search terms tenant-scoped, bounded, and out of logs. Match configured brand terms and spelling variants against normalized query text and label query coverage. Rank visible queries at impression-weighted average positions 4–20 with a configurable impression floor (proposed 100 over the selected range). Test pagination/caps, repeated imports, failure recovery, credential scope, country mapping, timezone, both brand classes and the browser report. |
| 7. Hostname | Derive hostname from the accepted normalized Origin where available, and show Unknown where a trustworthy source value is unavailable. Signed linked events inherit the landing hostname for attribution. Report a hostname breakdown with explicit pageview and entry semantics. Test two allowed hostnames under one key producing one visitor-day, unknown-origin behavior, and dashboard breakdown. |
| 8. Outbound and downloads | Add automatic click tracking with a data attribute opt-out. Allow only the destination hostname or bounded basename as the sole property for its corresponding event. Keep reserved built-in properties under explicit validation and existing property governance. Test navigation and download detection, opt-out, DNT, stripped URL secrets, old embeds, the browser report, and before/after raw and gzip snippet bytes. After deploy verify the public edge body and content-derived ETag against the build, then repeat from representative edges after the effective cache window. See `manyforge-s6ca`. |
| 9. Bot signals | Look up data-centre ranges locally from a versioned, refreshed source using only the transient IP. Store the signal and flag. Use a bounded in-memory visibility/time signal with existing visitor-day context, no client persistence, and explicit unknown coverage for old snippets, blocked beacons or other missing signals. Specify when a matured visit with no engagement can be flagged, and preserve stored events. Test IPv4/IPv6 classification, expired feed and missing signal behavior, DNT and bot reporting in the browser. Verify the snippet edge cache step for this change too. |
| 10. Dates, export and annotations | Add bounded custom range and IANA timezone selection with explicit DST and comparison rules. Project reporting dates from timestamps as available, preserving UTC attribution. Expose the authenticated aggregate report API and CSV with the selected filters, freshness, range and spreadsheet-safe escaping. Add site-scoped written annotations dated for display on the series. Test dates and DST, CSV parity and escaping, read/write scope, data coverage, and browser coverage for date selection, export and annotations. |

Google's sources describe the read-only OAuth scope, Pacific dates, API limits and incomplete
query coverage. [Authorization](https://developers.google.com/webmaster-tools/v1/how-tos/authorizing)
[Search Analytics API](https://developers.google.com/webmaster-tools/v1/searchanalytics/query)
[Performance data limits](https://developers.google.com/webmaster-tools/v1/how-tos/all-your-data)
[Privacy filtering](https://developers.google.com/search/blog/2022/10/performance-data-deep-dive)

## Acceptance and release tests

- Unit tests with a fixed clock cover normalization, classification precedence, exact host and
  subdomain boundaries, Google/AI overrides, paid tags, unknown campaign evidence, date and
  filter validation. Changing the rules cannot change a stored row's channel. Test old snippet
  and old signed and unsigned ingest payloads, DNT, prohibited property keys and response
  parity.
- Postgres integration tests cover first pageview ties and concurrent arrivals, prior-day and
  post-midnight events, midnight salt rotation with unchanged IP/UA and no cross-day match,
  another site's hash, both address families and mapped IPv4 through both real HTTP ingestion
  paths, and signed ingest with valid, missing, tampered, expired and rotated credentials.
  Assert raw IP/UA and old tab UUIDs are absent from persisted data and verify failure
  redaction. Cover malformed/oversized inputs, per-key limits, orphaned events, collection and
  forwarding opt-outs, both goal kinds, retries, overlapping browser/backend events, goal
  activation and archive boundaries, an out-of-order funnel, bot exclusion, and exact
  filtered denominators.
- Migration and worker integration cover populated up/down, catch-up, duplicate sweeps, late
  commits, failed rollups, freshness/retention, concurrent moves or merges, and aggregate
  reconciliation against independently calculated fixture totals. For every new authenticated
  endpoint exercise two tenant roots, sibling businesses, an authorized caller with the wrong
  business/site pair, a foreign goal, a missing ID and a denied writer. Test the HTTP status and
  body parity for foreign/unknown site IDs.
- Go contract tests check the API and permission wiring. Run relevant Go unit and integration
  suites, `make sdk-check`, Angular unit and build checks, and Playwright browser cases for
  landing pages, landing-by-referrer, channel, attributed custom-event counts, goal breakdowns,
  ordered steps, Page by country
  and shared filters. Include the signing setup screen and a browser-to-signed fixture in the
  acquisition slice. Test loading, incomplete coverage, refresh with saved filters and an empty
  site. Add the browser and backend coverage outlined for each follow-up.
- For production, verify migration and release health, then a browser hit and signed test event
  on an authorized test site, rollup catch-up, report freshness and the correct landing/source
  pairing. If a later slice modifies `a.js`, verify the public edge response against the
  built snippet before reporting that slice live.

## Search Console implementation decisions

The owner approved delegated read-only Google OAuth. Store a separately sealed grant per
analytics site, bind consent to the initiating principal, and require property selection after
consent. Imports use finalized Pacific dates and replace one day atomically. The site may be
disconnected independently. A tenant transfer invalidates the grant.

For aggregate page matching across several hostnames, migration 161 records the accepted domain
origin on browser events. This keeps the existing visitor hash and collector contract. The
standalone hostname breakdown remains item 7. Visits and eligible same-day goals are projected
from complete UTC visitor-days into Pacific landing days as those Google dates are imported.
Days predating origin coverage show Google metrics and are unavailable for traffic comparison.
See the [Search Console runbook](../../docs/runbooks/analytics-search-console.md).

## Owner review

1. Approve wider rollups with the storage and worker cost above, or choose bounded raw-event
   reads and revise the existing drill-down tracker acceptance criteria.
2. Pick Search Console authentication before item 6 implementation. Recommended for a multi-tenant
   product is delegated Google OAuth with read-only scope, tenant-bound state, per-site encrypted
   refresh tokens, reauthorization, and reconnect handling. A per-tenant service account with
   property-specific access is an option for an operator-managed rollout. It requires the tenant
   to grant property access and provision credentials. Prefer short-lived workload identity
   where available and keep private keys out of the product UI and logs. See Google’s
   [web-server OAuth flow](https://developers.google.com/identity/protocols/oauth2/web-server),
   [service-account flow](https://developers.google.com/identity/protocols/oauth2/service-account)
   and [Search Console property permissions](https://support.google.com/webmasters/answer/7687615).
3. Items 1, 2 and 4 ship first. They report visit attribution and matched custom-event counts.
   Goal rates and the same-day signup-to-install report arrive with item 3. Confirm this release
   split. Approve the backend's same-day-only, props-free contract before sharing it with Sysward.

Implementation starts after owner review. Cross-day or cross-site attribution is outside the
privacy model. Search Console impressions and clicks cannot be joined to an individual visitor.
