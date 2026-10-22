# Dev tools are pinned in tools/go.mod and run with `go tool` (ADR-0002).
# On Windows without make, run the commands on the right directly.
TOOL := go tool -modfile=tools/go.mod

.PHONY: build test test-unit cover-rating lint generate check-generated up down

build:
	go build -o bin/metra ./cmd/metra

# Unit + integration tests. Integration tests need Docker.
test:
	go test -race -count=1 ./...

# Unit tests only, no Docker.
test-unit:
	go test -short ./...

# The rating package must keep 90 %+ statement coverage (NFR-10).
cover-rating:
	go test -coverprofile=rating.cov ./internal/rating/
	go tool cover -func=rating.cov | awk '/^total:/ { pct = $$3 + 0; print "internal/rating coverage: " $$3; if (pct < 90) { print "below 90%"; exit 1 } }'

lint:
	$(TOOL) golangci-lint run ./...

generate:
	$(TOOL) sqlc generate

# Fails if generated code is out of date with the SQL.
check-generated:
	$(TOOL) sqlc diff

up:
	docker compose up --build

down:
	docker compose down
