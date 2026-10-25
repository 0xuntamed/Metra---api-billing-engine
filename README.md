# Metra

A usage metering and billing engine. Companies send usage events; Metra counts them, applies a pricing plan, and produces deterministic, auditable invoices.

The full specification is in [docs/requirements.md](docs/requirements.md). Current status: **Phase 4 (late data, rollups, webhooks, limits)** is built: idempotent event ingest, customers, meters, versioned plans with limits, subscriptions, the pure rating library, invoices (drafted, finalized with a content hash, voided, exported as JSON and PDF, explained down to the events), hourly rollups checked against raw events at finalize, late events billed as adjustments under the original plan, signed webhooks, and entitlements. Measured performance is in [docs/benchmarks.md](docs/benchmarks.md).

## Quick start

Requires Docker.

```bash
docker compose up --build -d
```

This starts Postgres, runs the migrations, and starts the API (`metra serve`) and a worker (`metra worker`: rollups, threshold alerts, webhook delivery).

Create a tenant and its first API key:

```bash
docker compose run --rm metra tenant create -name "Acme" -currency USD
```

Send usage events with the printed `api_key`. Retrying the same request is safe: repeats come back as `duplicate`.

```bash
curl -H "Authorization: Bearer $METRA_KEY" http://localhost:8080/v1/events -d '{"events":[{"event_id":"req_1","customer_id":"cus_acme","event_type":"llm.completion","occurred_at":"2026-10-22T09:14:03Z","properties":{"model":"large","tokens":812}}]}'
```

## Endpoints

| Method and path | Purpose |
|---|---|
| `GET /healthz`, `GET /readyz` | Liveness and database readiness. No key needed. |
| `POST /v1/events` | Ingest 1 to 1,000 events. Each gets `accepted`, `duplicate`, `conflict`, or `invalid`. |
| `GET /v1/events?customer_id=&from=&to=&limit=&cursor=` | One customer's events, oldest first, paged. |
| `POST /v1/customers`, `GET /v1/customers/{external_id}` | Customers, addressed by your own customer ID. |
| `POST /v1/meters`, `GET /v1/meters`, `GET /v1/meters/{key}` | Meters: `count`, `sum`, `max`, `unique_count`, with filters. Meters never change once created. |
| `POST /v1/plans`, `GET /v1/plans/{key}` | Plans, addressed by your own key. |
| `POST /v1/plans/{key}/versions`, `GET .../versions/{n}`, `POST .../versions/{n}/publish` | Plan versions: created complete as drafts, then published. A published version never changes. Prices are decimal strings. Optional `limits: [{meter, soft_limit, hard_limit}]`. |
| `POST /v1/subscriptions`, `POST /v1/subscriptions/{id}/end`, `POST /v1/subscriptions/{id}/change` | Assign a published version to a customer, end it, or change plan mid-period in one step. |
| `GET /v1/customers/{external_id}/subscriptions` | A customer's subscriptions. |
| `POST /v1/invoices/draft` `{customer_id, period: "2026-09"}` | Create or refresh the draft invoice for a calendar month (UTC). |
| `POST /v1/invoices/{id}/finalize`, `POST /v1/invoices/{id}/void` | Freeze an invoice after its period's watermark (end + 24 h), or void it. Both are idempotent. |
| `GET /v1/invoices/{id}`, `/json`, `/pdf` | Read an invoice. `sha256` of the `/json` body is the invoice's `content_hash`. |
| `GET /v1/invoices/{id}/lines/{line_id}/explain` | The calculation steps and the events behind a line, re-checked against them. |
| `GET /v1/customers/{external_id}/invoices` | A customer's invoices. Late events for a finalized month appear as adjustment lines on the next one. |
| `GET /v1/customers/{external_id}/entitlements/{meter}` | This month's usage, limits, remaining, and whether each limit is reached. Current to the last committed event. |
| `GET /v1/customers/{external_id}/usage?meter=&from=&to=&granularity=hour\|day` | Usage over time, from the hourly rollups. |
| `POST /v1/webhooks/endpoints`, `GET /v1/webhooks/endpoints`, `POST /v1/webhooks/endpoints/{id}/disable` | Webhook endpoints for `invoice.finalized`, `invoice.voided`, `threshold.reached`. The signing secret is returned once. |
| `POST /v1/api-keys`, `GET /v1/api-keys`, `POST /v1/api-keys/{id}/revoke` | API keys. The plain key is returned once. |

Everything under `/v1` needs `Authorization: Bearer <api_key>`. Errors use `{"error": {"code", "message", "details"}}`.

## Receiving webhooks

Delivery is at least once, so deduplicate by the `Metra-Message-Id` header. Check each request: `Metra-Signature` is `v1=` followed by the hex HMAC-SHA256 of `Metra-Timestamp + "." + body`, keyed with the endpoint's secret. Reject old timestamps to stop replays. Failed deliveries are retried with backoff, 15 attempts over about a day. Endpoints must use `https` and a public address; the Compose stack sets `METRA_WEBHOOK_ALLOW_INSECURE=true` so a local `http` receiver works. See [ADR-0010](docs/decisions/0010-webhooks-and-limits.md).

## Development

Go 1.26 and Docker. Dev tools are pinned in `tools/go.mod` and run with `go tool` (see [ADR-0002](docs/decisions/0002-go-tool-directives.md)).

```bash
go test -short ./...                                    # unit tests
go test -count=1 ./...                                  # + Postgres integration tests (Docker)
go tool -modfile=tools/go.mod golangci-lint run ./...   # lint
go tool -modfile=tools/go.mod sqlc generate             # regenerate DB code
go run ./cmd/metrabench ingest -key $METRA_KEY          # ingest load test (stack must be up)
```

## Layout

```
cmd/metra/           single binary: serve | worker | migrate | partitions create | tenant create | apikey create|revoke
cmd/metrabench/      ingest load test, aggregation and entitlement benchmarks
internal/auth/       tenants, API keys, tenant scope
internal/canonjson/  canonical JSON (payload hashes, later invoice hashes)
internal/customer/   customers
internal/ingest/     event validation, dedup, append, partitions, listing
internal/meter/      meter definitions and aggregation SQL
internal/money/      currencies (ISO 4217 minor units) and half-to-even rounding
internal/rating/     PURE rating library: no I/O, no clock, exact arithmetic
internal/plan/       plans, versions, price components, subscriptions
internal/invoice/    drafts, finalize, void, adjustments, canonical JSON and hash, explain, PDF; golden tests in testdata/
internal/aggregate/  hourly rollups by transaction ID, rollup check at finalize
internal/outbox/     transactional outbox, signed webhook delivery
internal/limit/      limits, entitlements, usage series, threshold alerts
internal/httpapi/    routing, middleware, error shape, handlers
internal/platform/   config, logging, database, validation
migrations/          forward-only SQL migrations, embedded in the binary
docs/                requirements, decisions (ADRs), benchmarks
```
