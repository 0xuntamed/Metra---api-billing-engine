# ADR-0010: Webhooks, outbound request safety, and limits

**Status:** accepted (Phase 4)
**Requirements:** FR-WHK-01..04, FR-LIM-01..03, NFR-06

## Context

Tenants need to hear about finalized and voided invoices, and about customers reaching their limits (FR-WHK-01). A webhook must exist exactly when its state change committed (FR-WHK-02), be delivered at least once with backoff (FR-WHK-03), and be signed (FR-WHK-04). Endpoint URLs come from tenants, so the server's outbound requests must not become a way into private networks (server-side request forgery, SSRF). Entitlements must answer in under 50 ms at p99 (FR-LIM-03), from data the aggregator keeps.

## Decision

### Outbox and delivery

**A transactional outbox.** `outbox.Enqueue` runs inside the caller's transaction. It inserts the message, and one delivery for each enabled endpoint of the tenant that subscribes to the event type. If the state change rolls back, so does the message.
- `invoice.finalized` is written in the finalize transaction, and `invoice.voided` in the void transaction.
- `threshold.reached` is written in the aggregator's batch transaction.

`outbox_messages` is append-only. Its `id` is the message ID, and `body` holds the exact bytes delivered and signed: `{"id", "type", "created_at", "data"}`.

**A dispatcher with leases.** The worker role runs it next to the aggregator. Each pass claims due deliveries with `FOR UPDATE OF ... SKIP LOCKED`, sets a 60 s lease (the next attempt time), and counts the attempt. Then it sends each request:
- **2xx:** the delivery is done.
- **Anything else, or a transport error:** the next attempt waits 10 s, doubling up to 6 h, with ±20 % jitter.
- **After 15 attempts:** the dispatcher gives up, sets `failed_at`, and logs an error.

A dispatcher that dies mid-request leaves the lease to expire, so the delivery is sent again: at least once. Receivers deduplicate by message ID. Disabling an endpoint stops new deliveries and pending retries; those stay pending and are never sent.

**Signed requests.** Each request carries these headers:
- `Metra-Message-Id`
- `Metra-Event-Type`
- `Metra-Timestamp` (Unix seconds)
- `Metra-Signature: v1=<hex HMAC-SHA256(secret, timestamp + "." + body)>`

The timestamp is part of what is signed, so a receiver that checks it (`outbox.Verify` compares in constant time, with a tolerance) rejects replays of old requests. The secret is `whsec_` plus 32 random bytes. It is shown once, at creation. Unlike API keys (ADR-0001), it must be stored readable, because the server signs with it. It is never logged.

### Outbound request safety (SSRF)

- **The URL:** at most 2,048 characters, absolute, `https` only, and with no credentials in it.
- **Address check at connect time:** the client checks the resolved IP address on every connection, so DNS tricks cannot get around it. It refuses:
  - loopback, private and unspecified addresses;
  - link-local addresses and multicast;
  - `100.64.0.0/10` (carrier-grade NAT).
- **The client:** it never follows redirects and uses no proxy. It times out after 10 s and reads at most 64 KiB of the response.
- **Local development:** `METRA_WEBHOOK_ALLOW_INSECURE=true` allows plain `http` and private addresses, so a receiver on the same machine or the Compose network works. It is off by default, and the worker warns at startup when it is on. Only `docker-compose.yml` sets it.

### Limits and entitlements

**Limits are part of a plan version.** `"limits": [{meter, soft_limit, hard_limit}]`, at most 50, and immutable like the rest of the version. Rules:
- At least one of the two limits is set, and soft ≤ hard.
- Values are non-negative, with at most 12 decimal places.
- Only `count`, `sum` and `max` meters can have limits, because `unique_count` rollups cannot be added across hours.

Limits apply to the customer's usage in the current calendar month (UTC). A hard limit is reported, never enforced: the tenant decides whether to block (FR-LIM-02).

**Entitlements are rollups plus the recent delta** (FR-LIM-03). One read-only `REPEATABLE READ` transaction reads:
- the meter's cursor;
- the month's rollups;
- the raw events above the cursor, found through the `(tenant_id, ingest_xid)` index.

Used is the sum (or count, or max) of the two parts. Nothing is counted twice or missed, and the answer is current, not as old as the last aggregator pass. `remaining = max(hard - used, 0)`. An unknown customer is `404`: answering "no usage, no limits" would let a caller that gates on entitlements wave it through.

**The usage series reads rollups only**, by hour or day, over at most 400 days. `unique_count` meters support hours only. It lags the aggregator by at most one pass.

**`threshold.reached` fires from the aggregator.** After a batch's rollups are written, in the same transaction, the hook works out which customers in the batch have a limit on the meter. For each, it compares the month's rolled-up usage with each level. The first time a level is reached for a (customer, meter, month), it inserts a `threshold_alerts` row, whose primary key makes it once only, and enqueues the webhook. Usage grows only when a customer's events are rolled up, so only the batch's own customers are checked.

## Consequences

- Webhooks never report a change that rolled back, and never miss one that committed.
- Receivers must deduplicate by `Metra-Message-Id`, and should check `Metra-Timestamp`.
- Known gaps, for Phase 6 hardening: NAT64 (`64:ff9b::/96`) and other special-purpose ranges are not blocked yet. There is no API to see deliveries, re-enable an endpoint, or replay failed deliveries.
- A customer moved mid-month to a lower limit they already exceed gets the alert with their next rolled-up event, not at the plan change.
- Threshold alerts are as current as the rollups (one aggregator pass behind), while entitlements are current to the last commit.
