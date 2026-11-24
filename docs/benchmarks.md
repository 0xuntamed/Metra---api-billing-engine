# Benchmarks

Measured results for the non-functional requirements (section 12). Each entry records the date, code, hardware, method, and the real number. Numbers from a laptop are for spotting regressions, not for production capacity planning.

## Summary

| ID | Requirement | Target | Result (laptop) | Status |
|---|---|---|---|---|
| NFR-01 | Ingest throughput, one node, with dedup | ≥ 5,000 events/s | 2026-10-25, Phase 4 (worker running): **23,300 events/s** (batches of 100), **28,700** (batches of 1,000) | ✅ met |
| NFR-02 | Ingest p99, batch of 100, normal load | < 100 ms | 2026-10-25: **90 ms** with 1 client; **94 ms** with 4 clients (5,800 events/s) | ⚠️ borderline |
| FR-LIM-03 | Entitlement check p99 | < 50 ms | 2026-10-25, server side: **14 ms** idle (1 client), **24 ms** idle (4 clients, 480/s); **67 ms** during 5,400 events/s of ingest | ⚠️ met idle, missed under load |
| FR-AGG-02 | Rollups keep up with ingest | no backlog | Caught up within 0.5 s of every run, up to 28,700 events/s, and with all load on one customer | ✅ met |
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

## Phase 4: ingest with rollups, and entitlements (2026-10-25)

**Code:** commit `d786c02`. Same machine and Postgres settings as above, except `max_parallel_workers_per_gather=6` (ADR-0005). The Compose stack runs `metra serve` and `metra worker`: the aggregator rolls up every event as it arrives, one `sum` meter (`bench_input_tokens`), and the webhook dispatcher. Each event now also updates the `(tenant_id, ingest_xid)` index (ADR-0008).

### Ingest (NFR-01, NFR-02)

| Clients | Batch | Requests | Events/s | p50 | p95 | p99 | max | Rollup backlog at the end |
|---|---|---|---|---|---|---|---|---|
| 1 | 100 | 477 | 1,588 | 61.2 ms | 75.6 ms | **90.0 ms** | 102 ms | 400 events, gone in 0.5 s |
| 4 | 100 | 1,741 | 5,799 | 68.9 ms | 85.6 ms | **94.0 ms** | 117 ms | none |
| 16 | 100 | 6,989 | **23,265** | 65.6 ms | 103.3 ms | 130.5 ms | 479 ms | none |
| 8 | 1,000 | 867 | **28,744** | 237.7 ms | 477.0 ms | 725.4 ms | 943 ms | none |
| 8 | 1,000, **one customer** | 654 | 21,502 | 332.2 ms | 601.1 ms | 826.4 ms | 960 ms | 4,000 events, gone in 0.5 s |

The numbers are a little better than in Phase 1 despite the extra index and the worker. That is within this laptop's run-to-run spread (up to 2x), so the fair reading is "no measurable cost", not "faster". After all runs, the rollups held exactly as many events as the `events` table (3,004,600), and the worker logged no errors. With all load on one customer (R-3), the aggregator still kept up: a meter has one cursor and one batch at a time, so a hot customer's rollup rows are written by a single transaction per batch.

### Entitlements (FR-LIM-03)

**Method:** `metrabench entitlements` creates the meter and the ingest benchmark's 100 customers, then N clients call `GET /v1/customers/{id}/entitlements/bench_input_tokens` for random customers. Each customer has about 20,000 events this month, all in rollups. Server-side figures come from the access log. Client figures include the HTTP round trip on the same machine.

| Load | Requests/s | Client p50 / p99 | Server p50 | Server p95 | Server p99 | Server max |
|---|---|---|---|---|---|---|
| Idle, 1 client | 190 | 4.5 / 18.0 ms | 3.5 ms | 7.5 ms | **14.2 ms** | 34 ms |
| Idle, 4 clients | 481 | 6.9 / 28.2 ms | 5.4 ms | 14.2 ms | **24.1 ms** | 77 ms |
| 4 clients, during 4-client ingest (5,400 events/s) | 221 | 12.6 / 75.9 ms | 10.7 ms | 42.7 ms | **66.8 ms** | 180 ms |

**A plan fix was needed first.** The first measurement gave p50 48 ms and p99 118 ms with one idle client. After five executions, Postgres switched the prepared recent-events query to a generic plan. Not knowing the cursor value, that plan used the `(customer, occurred_at)` index and filtered the customer's whole month: 124 ms for 20,228 rows, against 0.07 ms on the `(tenant_id, ingest_xid)` index. The entitlement transaction and the INV-3 check now set `plan_cache_mode = force_custom_plan` locally.

**Under ingest load, the queries are not the bottleneck.** Measured mid-load:
- **Recent-events part:** 0.5–1.7 ms, with 500 to 2,600 events past the cursor.
- **Rollup part:** 0.1–0.2 ms.

The rest of the tail is the request's round trips while the load clients, the API, and Postgres compete for 4 cores. Ingest p99 rose from 94 ms to 170–196 ms in the same windows.

**Options, for Phase 6 on representative hardware:**
- Fold the entitlement transaction's statements (clock, cursor, rollups, recent events, limits) into two, cutting the round trips from about ten to six.
- Measure with the load generator on another machine.
- If the recent-events part grows, add an index on `(tenant_id, customer_external_id, ingest_xid)`, at an ingest cost to be measured.

## How to reproduce

```bash
docker compose up --build -d
KEY=$(docker compose run --rm -T metra tenant create -name bench | sed -nE 's/.*"api_key": "([^"]+)".*/\1/p')
go run ./cmd/metrabench entitlements -key "$KEY" -workers 4 -duration 5s    # creates the meter first
go run ./cmd/metrabench ingest -key "$KEY" -workers 4 -batch 100 -duration 30s
go run ./cmd/metrabench entitlements -key "$KEY" -workers 4 -duration 30s
```

```bash
docker run -d --name metra-bench-pg -e POSTGRES_USER=metra -e POSTGRES_PASSWORD=metra -e POSTGRES_DB=bench -p 127.0.0.1:15432:5432 postgres:16-alpine
go run ./cmd/metrabench aggregate -database-url "postgres://metra:metra@127.0.0.1:15432/bench?sslmode=disable"
go run ./cmd/metrabench draft -database-url "postgres://metra:metra@127.0.0.1:15432/bench?sslmode=disable" -reuse
```

From Phase 6, benchmarks run on the stack in `docker-compose.bench.yml`: Postgres with production-like settings (synchronous commit still on), a larger API connection pool, and Postgres published on `127.0.0.1:15432` for the database benchmarks. Every `metrabench` mode takes `-json FILE` to save its results with the client machine's details.

```bash
docker compose -p metrabench -f docker-compose.yml -f docker-compose.bench.yml up --build -d
```
