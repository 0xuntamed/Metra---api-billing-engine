# ADR-0004: Event table partitioning, dedup table, and index

**Status:** accepted (Phase 1)
**Requirements:** FR-ING-03, FR-ING-07, FR-ING-10, FR-ING-11, NFR-03

## Context

FR-ING-10 partitions `events` by month of `occurred_at`. Postgres requires every unique index on a partitioned table to include the partition key, so `events` cannot enforce the `(tenant_id, event_id)` idempotency key itself. Events can also arrive for months that have no partition yet: very late events and backfills.

## Decision

**Dedup table.** `event_keys(tenant_id, event_id)` is an unpartitioned table whose primary key is the idempotency key. One transaction inserts into `event_keys` with `ON CONFLICT DO NOTHING RETURNING`, reads the stored hash for keys that already existed, and inserts only the new events into `events`. Keys are sorted before insert so overlapping batches lock rows in the same order and cannot deadlock. A concurrent insert of the same key waits for the other transaction, so exactly one wins (INV-1).

**Partitions.** Monthly range partitions named `events_pYYYY_MM`, created by application code, not migrations:

- `metra migrate`, `metra serve` startup, and a daily job in `serve` create partitions from last month to two months ahead. An advisory lock makes concurrent runs safe.
- `metra partitions create -from YYYY-MM -to YYYY-MM` covers backfills.
- A `DEFAULT` partition catches everything else. Rows in it are logged at error level with `alert=events_default_not_empty`, because they block creating their month's partition. This log line is the FR-ING-11 alert until Prometheus metrics exist (NFR-07).
- `occurred_at` before 1970 is rejected at ingest.

**Append-only.** Triggers refuse `UPDATE`, `DELETE`, and `TRUNCATE` on `events`, `event_keys`, and `meters` (SQLSTATE 23001). Detaching or dropping whole partitions for retention (Phase 6) bypasses them on purpose.

**Index.** One secondary index, `(tenant_id, customer_external_id, occurred_at)`, serves both event listing and meter aggregation. Aggregation filters `event_type` after the index lookup. Each extra index slows ingest, and most customers send only a few event types. The NFR-03 benchmark in `docs/benchmarks.md` measures this choice.

## Consequences

- Each accepted event costs two inserts: `event_keys` and `events`.
- `event_keys` grows without limit and is not partitioned. Its size and archival are reviewed in Phase 6 (R-2).
- If a tenant sends many event types per customer, aggregation reads rows it then discards. If that shows up in the benchmarks, add `event_type` to the index in a new migration.
