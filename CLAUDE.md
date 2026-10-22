# CLAUDE.md

The source of truth is `docs/requirements.md`. Follow section 15. Work one phase at a time.

## Commands

No `make` on the Windows dev machine: run the right-hand side of the Makefile directly.

| Task | Command |
|---|---|
| Unit tests (no Docker) | `go test -short ./...` |
| All tests (needs Docker) | `go test -count=1 ./...` (CI adds `-race`; it needs cgo) |
| Lint | `go tool -modfile=tools/go.mod golangci-lint run ./...` |
| Regenerate sqlc code | `go tool -modfile=tools/go.mod sqlc generate` |
| Local stack | `docker compose up --build` |
| Ingest load test (stack up) | `go run ./cmd/metrabench ingest -key <api key>` |
| Aggregation benchmark | `go run ./cmd/metrabench aggregate -database-url <throwaway db>` |

## Conventions

- All SQL lives in sqlc query files (`internal/<module>/queries.sql`). Every query on a table with a `tenant_id` column scopes by it; `internal/platform/db/tenantscope_test.go` enforces this.
- Migrations in `migrations/` are forward only: no `-- +goose Down`.
- Errors use the standard shape from section 11 (`internal/httpapi/respond.go`).
- Never log headers, API keys, or the database URL (NFR-06).
