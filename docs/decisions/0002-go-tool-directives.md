# ADR-0002: Pin dev tools in a separate tools module

**Status:** accepted (Phase 0)

## Context

The project needs sqlc, golangci-lint, and goose at fixed versions on every machine and in CI. The main dev machine is Windows without `make` or a C compiler. Adding these tools to the main `go.mod` would pull their large dependency trees into the application's module graph and could force upgrades of shared dependencies.

## Decision

- The tools are pinned with Go 1.24+ `tool` directives in `tools/go.mod`, a separate module.
- They run with `go tool -modfile=tools/go.mod <tool>`. The first run builds the tool; later runs use the build cache.
- The `Makefile` wraps these commands for CI and Linux. On Windows, run them directly (see `CLAUDE.md`).

## Consequences

- No separate installs: Go is the only prerequisite besides Docker.
- The application's `go.mod` holds only application dependencies.
- The first lint run builds golangci-lint, which takes about 2 minutes.
- Upgrading a tool: `cd tools && go get -tool <module>@<version> && go mod tidy`.
