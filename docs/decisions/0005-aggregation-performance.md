# ADR-0005: Meter aggregation performance (NFR-03)

**Status:** **accepted** (2026-10-22). Part 1 (query rewrites) is done. Part 2: option A chosen, with option C as the fallback if Phase 6 misses the target.
**Requirements:** NFR-03, FR-MTR-02, FR-MTR-03, FR-MTR-05, FR-AGG-04, INV-3

## Context

NFR-03 asks for a draft invoice over 10 million events for one customer in under 5 seconds. FR-AGG-04 and INV-3 say invoices compute usage from **raw events**, not from rollups. The Phase 1 early check (`docs/benchmarks.md`) timed the first version of the aggregation queries on a laptop with default Postgres settings:

| `count` | `count` + filter | `sum` | `sum` + filter | `max` | `unique_count` |
|---|---|---|---|---|---|
| 2.4 s | 11.0 s | 20.1 s | 21.6 s | 18.1 s | 53.5 s |

(medians). Profiling showed the scan of the 2.4 GB partition takes about 2 s. Almost all of the rest is jsonb work on each row:

- The filter ran a `jsonb_each` subquery for every row.
- `sum`/`max` looked up the value property about five times per row, through separate `FILTER` clauses.
- `unique_count` used `count(DISTINCT jsonb)`, which sorts 10M values in one process.

## Decision, part 1 (done in Phase 1): rewrite the queries

Same semantics, guarded by the existing meter tests:

1. **Filters as one containment check.** Filters are expanded into every combination of one allowed value per property, for example `[{"model":"large"}, {"model":"small"}]`. The query tests `properties @> ANY($sets)`. Meter creation rejects filters with more than 1,000 combinations.
2. **Fewer lookups for `sum`/`max`.** The missing and invalid counts are derived from `count(expr)` instead of separate `FILTER` aggregates.
3. **`unique_count` as `GROUP BY`.** One lookup per row, grouped by value in a parallel hash aggregate, then the groups are counted.

**Result (medians, same data and settings):** `count` 1.3 s ✅, `count` + filter 2.5 s ✅, `unique_count` 4.9 s ✅, `sum` 12.3 s ❌, `sum` + filter 8.9 s ❌, `max` 8.6 s ❌.

## Open question, part 2: closing the gap for `sum` and `max`

`sum` and `max` still parse jsonb for every row: one type check and one numeric cast per event. Options:

| Option | Effect (measured or expected) | Cost and risk |
|---|---|---|
| **A. Tune Postgres parallelism.** Set `max_parallel_workers_per_gather` to 4–6 (compose, and the production checklist) and re-measure on real hardware in Phase 6. | Measured on this 4-core laptop: `sum` 6.3 s, `max` 5.0 s, `sum` + filter 5.4 s. A dedicated database host with more cores should get under 5 s, but that's not measured yet. | One config line, no design change. Parallel queries use more CPU per draft. Not proven until Phase 6. |
| **B. Per-meter extracted values.** At ingest, for each meter matching the event type, write `(meter, customer, occurred_at, ingested_at, value numeric)` to a side table. Backfill it when a meter is created. | Aggregation reads a typed column: expected around 1–2 s. | A second write path and storage per meter. Meters are immutable, so values never go stale, but it is a derived copy, like rollups. Drafts reading it conflicts with FR-AGG-04 ("invoices do not read rollups") unless the spec changes. |
| **C. Drafts from rollups, finalize from raw.** Drafts read per-meter hourly rollups (Phase 4). Finalize recomputes from raw events and reconciles (INV-3). | Drafts in milliseconds. Finalize stays slow: about 6–12 s at 10M events. | Changes FR-AGG-04 and moves NFR-03's meaning to drafts only. A draft can briefly differ from its finalized invoice while rollups lag. |
| **D. Relax NFR-03.** Define it per hardware class, or for a smaller event count. | None. | Changes a requirement. |

**Recommendation: A now, and plan C as the fallback.** A keeps the raw event log as the only input to invoices, which is the core correctness rule. It costs one setting and is already within 0.3–1.3 s of the target on a laptop. If the Phase 6 benchmark on representative hardware still misses 5 s, choose C. It fits the existing design (rollups arrive in Phase 4 anyway) and changes only which data drafts read, not what finalized invoices contain. B adds the most machinery for a gain C also gives.

## Decision, part 2 (accepted): option A, with C as the fallback

- **Now:** `docker-compose.yml` starts Postgres with `max_parallel_workers_per_gather=6`, the value measured above. The default `max_parallel_workers=8` and `max_worker_processes=8` stay as they are.
- **Production checklist:** set `max_parallel_workers_per_gather` to the database host's cores minus 2, up to 8. Raise `max_parallel_workers` and `max_worker_processes` to match if the host has more than 8 cores.
- **Phase 6:** re-measure NFR-03 on representative hardware with `metrabench aggregate`. If `sum` or `max` still takes 5 s or more, apply option C: drafts read rollups, and finalize recomputes from raw events and reconciles. That needs a spec change to FR-AGG-04, recorded in a new ADR.

## Consequences

- The aggregation SQL lives in `internal/meter/queries.sql`. Phase 3 lineage (FR-INV-07) stores the window and the filters, and the explain view re-runs the same query.
- `metrabench aggregate -reuse` re-times all six meter types on an existing seed, so any change to these queries can be checked quickly.
