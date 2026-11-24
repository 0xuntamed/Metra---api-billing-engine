# ADR-0012: The dashboard, its session, and health statistics

**Status:** accepted (Phase 5)
**Requirements:** FR-UI-01..06, NFR-01, NFR-06, INV-3

## Context

Phase 5 adds a web dashboard (FR-UI-01..06): usage, plans with a live preview, invoices with explanations, simulations, and a health view. Three questions:

1. **Credentials.** How does the dashboard call the API without the browser holding the API key? A key in browser JavaScript can be stolen by any script injection.
2. **Health data.** Where do the health numbers come from without slowing ingest (NFR-01)?
3. **Money.** How are amounts shown without floating-point mistakes?

## Decision

### A small backend for the frontend

The dashboard is a Next.js app (`web/`) with its own small server. The browser talks only to that server, and it forwards calls to the Metra API.

**The session.** The user pastes a tenant API key once. The server checks it with `GET /v1/customers?limit=1`, then **seals** it into the session cookie:
- AES-256-GCM, with a key derived (HKDF-SHA256) from `METRA_UI_SECRET`, at least 32 characters.
- The cookie is `httpOnly`, `SameSite=Strict`, and `Secure` when the dashboard is served over HTTPS. It expires after 8 hours.

The browser never sees the key again. The dashboard keeps no database and no session store: the cookie is the whole session. Rotating `METRA_UI_SECRET` signs everyone out.

**The proxy** (`/api/metra/...`) forwards a request only if all of these hold:
- **The route is allowed.** It is on an explicit list of the calls the dashboard makes. API key management, voids and webhooks are not on it.
- **Every path segment is a plain name**, so `..` or an encoded slash cannot reach another route.
- **The origin matches.** A write must come from the dashboard's own origin (`Origin` header). This is on top of `SameSite=Strict`.
- **The body is small:** at most 1 MiB.

It adds `Authorization: Bearer <key>` itself. On a `401` from the API, it clears the cookie. When the API is down, it returns `502` in the standard error shape (section 11). Nothing is logged with the key or headers (NFR-06).

**Headers.** The dashboard sends a content security policy that forbids framing, plugins, and forms posting elsewhere, plus `X-Frame-Options: DENY` and `Referrer-Policy: same-origin`. `no-referrer` would make browsers send `Origin: null` on form posts, which the origin check refuses.

### Health statistics

**Ingest outcomes are counted in memory.** Each API process counts accepted, duplicate, conflict, invalid and late events per tenant and minute. Every 5 seconds, and at shutdown, it adds them to `ingest_stats` with one upsert (`count = count + excluded.count`).
- The counts are additive, so any number of API processes can flush into the same rows.
- An ingest transaction never waits on a shared counter row. NFR-01 throughput is unchanged.
- A crash loses up to 5 seconds of counts. These are health numbers, not billing data. Billing always comes from the `events` table.

**Rollup lag** is read live: for each meter, the number of events past its cursor (capped at 10,000) and the age of the oldest one.

**Reconciliation records.** Every INV-3 check at finalize stores its outcome in `reconciliation_checks`: ok or mismatch, with the detail. A refused finalize is recorded too. The record is written in its own statement, and failing to write it never fails the finalize. Before this, a mismatch was only an alert in the logs.

The health view reads these through `GET /v1/stats/ingest` and `GET /v1/stats/pipeline`, both scoped to the tenant.

### Money in the UI

The API returns amounts as integer minor units and quantities as decimal strings. The dashboard formats amounts with `bigint` and the currency's exponent, from `web/lib/currencies.json`; a Go test fails if that file drifts from `internal/money`. It never computes a price. Charts use JavaScript numbers only to draw bars, and their tooltips and tables show the exact amounts.

## Consequences

- A stolen session cookie is as good as the key for 8 hours, but only through the dashboard's allowed routes. The key itself cannot be read back out of the cookie without `METRA_UI_SECRET`.
- The dashboard is stateless and can run as several replicas behind a load balancer, as long as they share `METRA_UI_SECRET`.
- The Compose file sets a fixed `METRA_UI_SECRET` for local development only. A real deployment must set its own.
- Ingest counts can be a few seconds stale, and can be slightly low after a crash. The health view says it updates every 10 seconds.
- The dashboard is a second process to build and run. CI lints, typechecks, tests and builds it.
