# Benchmarks

Measured results for the non-functional requirements (section 12). Each entry records the date, code, hardware, method, and the real number. Numbers from a laptop are for spotting regressions, not for production capacity planning.

## Summary

| ID | Requirement | Target | Result (2026-10-22, laptop) | Status |
|---|---|---|---|---|
| NFR-01 | Ingest throughput, one node, with dedup | ≥ 5,000 events/s | **18,000 events/s** (batches of 100), **21,200** (batches of 1,000) | ✅ met |
| NFR-02 | Ingest p99, batch of 100, normal load | < 100 ms | **97.7 ms** with 1 client; **126 ms** with 4 clients (5,400 events/s) | ⚠️ borderline |
| NFR-03 | Draft for one customer with 10M events | < 5 s | `count` 1.3 s, filtered `count` 2.5 s, `unique_count` 4.9 s; **`sum` 11.5 s, `max` 7.7 s** | ❌ not met: see [ADR-0005](decisions/0005-aggregation-performance.md) |

NFR-03 measures the meter aggregation alone, because a draft invoice (Phase 3) is mostly that query.

## Environment

- **Machine:** Intel Core i5-1135G7 (4 cores / 8 threads), 16 GB RAM, NVMe SSD, Windows 11.
- **Runtime:** Docker Desktop (WSL2 VM with 8 vCPUs and 7.6 GB RAM). Postgres 16 (`postgres:16-alpine`) with **default settings**: `shared_buffers=128MB`, `max_parallel_workers_per_gather=2`, `synchronous_commit=on`.
- **Code:** commit `a39a660` plus the ADR-0005 query rewrites.
- Timings vary up to 2x between runs on this machine (shared laptop CPU, VM disk). Each figure is the best or median of several runs, as labeled.

## NFR-01 and NFR-02: ingest

**Method:** `metrabench ingest` runs N concurrent clients against the Compose stack (`docker compose up`), each sending `POST /v1/events` batches for 30 s. Every event has a unique `event_id`, one of 100 customers, a time in the last hour, and three properties. Every event was `accepted`; no request failed.

| Clients | Batch | Requests | Events/s | p50 | p95 | p99 | max |
|---|---|---|---|---|---|---|---|
| 1 | 100 | 266 | 1,329 | 76.1 ms | 91.1 ms | **97.7 ms** | 122 ms |
| 4 | 100 | 1,630 | 5,413 | 76.4 ms | 98.9 ms | **126.1 ms** | 286 ms |
| 16 | 100 | 5,441 | **17,995** | 80.3 ms | 149.5 ms | 248.8 ms | 338 ms |
| 8 | 1,000 | 643 | **21,228** | 336.6 ms | 591.4 ms | 900.9 ms | 1,017 ms |

Latencies are measured at the client. The server's access log shows nearly the same (1 client: p50 73.6 ms, p99 94.2 ms), so network and port forwarding cost little. A batch of 1 takes 9.7 ms (p50).

**Where a batch of 100 spends its time:**

- Validation, canonical JSON, and hashing: 25 µs per event (`BenchmarkParse`), so about 2.5 ms per batch.
- Inside Postgres: about 12 ms for the `event_keys` insert (3.6 ms of it is the `tenant_id` foreign-key check) and 18 ms for the `events` insert. Each row updates three indexes.
- The rest is four round trips (`BEGIN`, two inserts, `COMMIT`) and the commit's `fdatasync` on the Docker Desktop VM disk.

**Cheap options if NFR-02 needs headroom (not done yet):**

- Drop the foreign key `event_keys.tenant_id`. The tenant is already proven by authentication.
- Run both inserts in one statement, as a CTE, to save a round trip.
- Use `COPY` for the events rows.

These belong in Phase 6, measured on representative hardware.

## NFR-03: meter aggregation over 10M events

**Method:** `metrabench aggregate` seeds a throwaway Postgres with 10,000,000 events for one customer, spread evenly over October 2026, plus 1,000,000 events for 100 other customers in the same partition. That's 11M rows and a 2.4 GB partition, seeded in 6 min 30 s with server-side `generate_series`, followed by `ANALYZE`. Properties are `{"model": "large"|"small", "tokens": 1..4000, "user": "u0".."u4999"}`. The tool then times `meter.Aggregate`, the same code invoices will use, three times per meter. `-reuse` re-times without re-seeding.

| Meter | Filter | Matched | First version | ADR-0005 queries | + 6 parallel workers |
|---|---|---|---|---|---|
| `count` | none | 10,000,000 | 1.8 / 2.4 s | 1.2 / 1.3 s | 1.0 / 1.1 s |
| `count` | `model=large` | 6,666,666 | 9.2 / 11.0 s | 2.3 / 2.5 s | 2.2 / 2.3 s |
| `sum(tokens)` | none | 10,000,000 | 15.5 / 20.1 s | 11.5 / 12.3 s | 6.1 / 6.3 s |
| `sum(tokens)` | `model=large` | 6,666,666 | 19.1 / 21.6 s | 7.0 / 8.9 s | 4.3 / 5.4 s |
| `max(tokens)` | none | 10,000,000 | 14.6 / 18.1 s | 7.7 / 8.6 s | 5.0 / 5.0 s |
| `unique_count(user)` | none | 10,000,000 | 51.0 / 53.5 s | 4.8 / 4.9 s | 3.3 / 3.4 s |

Cells are min / median. Every run returned exact results: for example, `sum` = 20,005,000,000 and `unique_count` = 5,000.

**Floor:** a parallel scan of the 2.4 GB partition alone takes about 1 s with 6 workers and about 2.2 s with 2. Everything above that is per-row jsonb work: each `properties -> 'key'` lookup costs about 1 to 2 s over 10M rows on this machine. ADR-0005 explains the rewrites and the open decision.

## How to reproduce

```bash
docker compose up --build -d
KEY=$(docker compose run --rm -T metra tenant create -name bench | sed -nE 's/.*"api_key": "([^"]+)".*/\1/p')
go run ./cmd/metrabench ingest -key "$KEY" -workers 4 -batch 100 -duration 30s
```

```bash
docker run -d --name metra-bench-pg -e POSTGRES_USER=metra -e POSTGRES_PASSWORD=metra -e POSTGRES_DB=bench -p 127.0.0.1:15432:5432 postgres:16-alpine
go run ./cmd/metrabench aggregate -database-url "postgres://metra:metra@127.0.0.1:15432/bench?sslmode=disable"
```
