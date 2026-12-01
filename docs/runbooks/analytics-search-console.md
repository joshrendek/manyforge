# Google Search Console for an analytics site

## Enable the connector

Create a Google OAuth client of type **Web application** in the instance's Google Cloud
project. Enable the Search Console API and configure its consent screen for the intended
audience. Register the exact instance origin plus `/analytics/search-console/oauth` as an
authorized redirect URI. The app requests the `webmasters.readonly` scope. For the hosted
instance the redirect URI is `https://hub.bluescripts.net/analytics/search-console/oauth`.
[Google OAuth setup](https://developers.google.com/identity/protocols/oauth2/web-server) ·
[Search Console scope](https://developers.google.com/webmaster-tools/v1/how-tos/authorizing)

Supply `MANYFORGE_SEARCH_CONSOLE_CLIENT_ID` and `MANYFORGE_SEARCH_CONSOLE_CLIENT_SECRET` through
the instance secret store. The connector uses the instance's 32-byte
`MANYFORGE_CONNECTOR_MASTER_KEY` and `MANYFORGE_PUBLIC_BASE_URL`. For Helm, enable
`searchConsole.enabled` and configure `secrets.searchConsole` to reference the Secret.
The default Secret is `manyforge-google-search-console` with keys `client-id` and
`client-secret`.

On custom ingress, redact the query string on the OAuth redirect path in any access logs.
The chart disables ingress-nginx access logging for that path. The application logs the
route pattern and relays the short-lived Google code in a browser fragment before loading the
SPA. The authenticated callback exchanges the code with PKCE and single-use state bound to the
initiating operator and site. Tokens are sealed with the business, tenant root, site and grant as
authenticated context. Workers can lease only active, due authorizations.

## Connect and read the report

1. In **Analytics → your site**, expand **Google Search Console** and select **Connect Google**.
   Sign in with a Google account that can read the property and select the property after consent.
2. Add brand terms and spelling variants one per line. The report matches normalized substrings
   in visible queries. Query opportunities have an impressions-weighted average position from 4
   to 20 and meet the configured impression threshold, which defaults to 100.
3. Select a goal or ordered funnel for the conversion column. Use the country and landing-page
   filters to compare audiences. Search Console always reports Google organic traffic.

Import starts with the latest finalized days and backfills up to the retained 90-day window.
Google page and country totals are imported independently of query detail. Google may omit query
terms and cap rows. Any capped or partially imported dates are marked in the report.
[Google Search Analytics data limits](https://developers.google.com/webmaster-tools/v1/how-tos/all-your-data)

The visit and conversion counts use the same UTC visitor-day attribution as the rest of
ManyForge. The snapshot groups those counts by the landing pageview's Pacific date and joins
daily aggregates by normalized origin, path and country. Origin coverage starts with migration
161. Browsers without a captured domain origin contribute to the displayed unmapped count.
Google and browser coverage varies by day, and the report shows both. Google clicks and visits
are measured by different systems and their counts can differ.

A transient failure is retried with exponential backoff. Reconnect if Google removes access.
Disconnect deletes the site's credentials and imported rows. Google permissions can also be
removed from the linked Google account. Keep in mind that a Google account's app-level
revocation can affect several connected properties. Site moves clear the connection and
whole-tenant transfers erase the grant and hide the previous import before reauthorization.

## Verify a deployment

- Confirm migration 161, readiness, and the production dashboard asset. The connector is
  disabled until the OAuth client is configured.
- Once configured, connect a test property and confirm a finalized date, page and country totals,
  visible queries, and an independent traffic coverage date. Save brand terms, select a goal,
  and verify the dashboard filters against those totals.
- Disconnect the test property and confirm its reports and pending imports are cleared.
