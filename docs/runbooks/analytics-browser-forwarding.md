# Forward browser-linked analytics events

Use this contract to send a committed backend action such as `signup_created` or
`first_agent_install`. A linked action can match an eligible visit on the same site and UTC day.
The entry is the first eligible browser pageview received that day. The browser visit and
backend action need the same end-user IP and User-Agent.

## Configure the client

Open the dashboard of the site collecting pageviews, then select **Manage site** and
**Server forwarding**. The settings link opens that specific site within its owning business.
Match the key shown in its forwarding panel against the key in the live snippet. This matters
when several sites have similar names or use the same origin. Enable forwarding and store
the one-time `mfs_` signing secret in the backend secret store. Continue
using the site's `mfk_` key in the snippet and in the ingest URL. Rotation immediately
invalidates the previous forwarding secret. Disabling forwarding, revoking the site or moving
the site to another business invalidates the forwarding secret.

## Send the event

Send `POST /api/v1/telemetry/ingest/{mfk_key}` over HTTPS with `Content-Type: application/json`.
Replace the illustrative timestamp and browser context below with the action's occurrence time
and the context received by your backend. Resolve the IP through your trusted ingress and use
the original browser User-Agent header. Keep both values in memory for forwarding and honor
the visitor's DNT and site opt-out. Skip forwarding if the context is missing or the visitor
opted out. An explicit `DNT: 1` header on a signed forwarding request drops the batch. Agent requests have their own context. Forward a first install only when the original
same-day browser context is already available to the embedding site.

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

Sign the exact transmitted body. Given Unix timestamp `t`, the MAC input is
`<t>.POST.<request-target>.<body>`. The request target includes the `/api/v1` prefix,
the publishable key and any query string. Compute HMAC-SHA256 using the full `mfs_` secret
as its key, hex-encode the MAC, and send `X-Telemetry-Signature: t=<t>,v1=<hex>`.
The signature clock tolerance is 300 seconds.

- Use linked-only batches. Event names follow the browser custom-event rules.
- Each context requires a bare IPv4 or IPv6 address of at most 45 bytes and a nonempty
  User-Agent of at most 1,024 bytes with no control characters. Linked events forbid
  `props`, `path` and `session_id`.
- Keep each body within 256 KiB and each batch within 1,000 events. Use an occurrence
  timestamp on the receiving UTC day. A same-day timestamp up to five minutes ahead is
  clamped to receipt.
- A valid request returns `202` with `accepted` and `dropped` counts. Acceptance means
  stored. Visit matches are computed asynchronously. Prior-day events are dropped.
  The endpoint returns 401 for missing, expired or invalid credentials, 400 for invalid
  batch structure, 413 for an oversized body and 429 for rate limits.
- Retries may add event hits. The report counts at most one matched visit per event name
  and UTC visitor-day. Avoid blindly repeating an event after an ambiguous response.

## Verify the rollout

Use a test site authorized for the deployment. Open its embed from a configured origin, send
a linked event with the browser context, and check **Acquisition** after the worker catches up.
Select the linked event to confirm which landing page and channel received it. The first full
UTC day after migration is the start of acquisition coverage.

Inspect the database settings used by the app role. Bind logging for connections used by
collection and forwarding must be disabled. If statement, slow-query or transaction sampling
logs are enabled, set `log_parameter_max_length` to zero for that role. Keep pgAudit bind
parameter logging disabled. The application sets the error bind parameter limit to zero before
sending a sensitive value and refuses collection or forwarding on unsafe connections. Keep raw
request data out of ingress and application traces. Check the acquisition rollup's freshness
and failure counters using the [analytics rollup runbook](analytics-rollups.md).

## Diagnose a 401

Use the response's `X-Request-Id` to find the hub log entry
`browser-linked analytics authorization rejected`. The log includes the resolved client ID
and a reason. The response stays uniform.

| Reason | What to check |
| --- | --- |
| `signer_not_found` | Check that forwarding is enabled on the analytics site whose key the caller uses. |
| `sealer_unavailable` | Check the hub's feedback master-key configuration. |
| `signer_query_error` | Check the database connection and the app role's permission to execute the signer resolver. |
| `secret_open_failed` | Check that the hub uses the sealing key that was active when forwarding was enabled. |
| `signature_mismatch` | Check the active site's secret, signature timestamp, method, exact request target and transmitted bytes. |
| `signer_changed` | Check for a rotation, disable, revoke or site move during ingest. |

The hub records successful forwarding updates with the selected client ID and the new enabled
status. Match that ID against the rejected request when two site names are similar.
