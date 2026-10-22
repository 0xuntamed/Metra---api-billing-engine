# Metra

A usage metering and billing engine. Companies send usage events; Metra counts them, applies a pricing plan, and produces deterministic, auditable invoices.

The full specification is in [docs/requirements.md](docs/requirements.md). Current status: **Phase 1 (ingest and meters)** is done: idempotent event ingest, customers, meters, and meter aggregation. Measured performance is in [docs/benchmarks.md](docs/benchmarks.md).

## Quick start

Requires Docker.

```bash
docker compose up --build -d
```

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
| `POST /v1/api-keys`, `GET /v1/api-keys`, `POST /v1/api-keys/{id}/revoke` | API keys. The plain key is returned once. |

Everything under `/v1` needs `Authorization: Bearer <api_key>`. Errors use `{"error": {"code", "message", "details"}}`.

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
cmd/metra/           single binary: serve | migrate | partitions create | tenant create | apikey create|revoke
cmd/metrabench/      ingest load test and aggregation benchmark
internal/auth/       tenants, API keys, tenant scope
internal/canonjson/  canonical JSON (payload hashes, later invoice hashes)
internal/customer/   customers
internal/ingest/     event validation, dedup, append, partitions, listing
internal/meter/      meter definitions and aggregation SQL
internal/httpapi/    routing, middleware, error shape, handlers
internal/platform/   config, logging, database, validation
migrations/          forward-only SQL migrations, embedded in the binary
docs/                requirements, decisions (ADRs), benchmarks
```
