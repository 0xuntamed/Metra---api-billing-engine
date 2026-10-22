# Metra

A usage metering and billing engine. Companies send usage events; Metra counts them, applies a pricing plan, and produces deterministic, auditable invoices.

The full specification is in [docs/requirements.md](docs/requirements.md). Current status: **Phase 0 (foundation)**: tenants, API keys, auth, health checks.

## Quick start

Requires Docker.

```bash
docker compose up --build -d
```

Create a tenant and its first API key:

```bash
docker compose run --rm metra tenant create -name "Acme" -currency USD
```

Call the API with the printed `api_key`:

```bash
curl -H "Authorization: Bearer $METRA_KEY" http://localhost:8080/v1/api-keys
```

## Endpoints (Phase 0)

| Method and path | Auth | Purpose |
|---|---|---|
| `GET /healthz` | none | Process is up. |
| `GET /readyz` | none | Database is reachable. |
| `POST /v1/api-keys` | key | Create a key. The plain key is returned once. |
| `GET /v1/api-keys` | key | List the tenant's keys. |
| `POST /v1/api-keys/{id}/revoke` | key | Revoke a key. Takes effect at once. |

## Development

Go 1.26 and Docker. Dev tools are pinned in `tools/go.mod` and run with `go tool` (see [ADR-0002](docs/decisions/0002-go-tool-directives.md)).

```bash
go test -short ./...                                    # unit tests
go test -count=1 ./...                                  # + Postgres integration tests (Docker)
go tool -modfile=tools/go.mod golangci-lint run ./...   # lint
go tool -modfile=tools/go.mod sqlc generate             # regenerate DB code
```

## Layout

```
cmd/metra/           single binary: serve | migrate | tenant create | apikey create|revoke
internal/auth/       tenants, API keys, tenant scope
internal/httpapi/    routing, middleware, error shape, handlers
internal/platform/   config, logging, database
migrations/          forward-only SQL migrations, embedded in the binary
docs/                requirements, decisions (ADRs), benchmarks
```
