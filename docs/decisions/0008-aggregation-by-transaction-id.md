# ADR-0008: Aggregation progress by transaction ID

**Status:** accepted (Phase 4)
**Requirements:** FR-AGG-01..05, INV-3, R-1

## Context

Rollups are a cache of the raw events (FR-AGG-04), built by a worker that must be restart safe and multi-instance safe (FR-AGG-02). Events are append-only, so progress cannot be marked on event rows. Spec v1.1 used a per-tenant cursor over `ingested_at`, reading up to `now() - settle_delay`.

`ingested_at` is when the ingest transaction **started**, not when it committed. A transaction that runs longer than the settle delay can commit after the cursor has moved past its timestamp. Its events then never reach the rollups. The rollup check at finalize (INV-3b) would then report a mismatch for that period forever, and finalize would stay blocked. The settle delay made this unlikely, not impossible (R-1).

## Decision

**Each event records its ingest transaction ID.** `events.ingest_xid bigint DEFAULT pg_current_xact_id()`. The value is a 64-bit transaction ID, so it never wraps around. The index `(tenant_id, ingest_xid)` serves the aggregator, the INV-3 check, and entitlements.

**The safe point is the oldest running transaction.** A batch first reads `pg_snapshot_xmin(pg_current_snapshot())`, before it writes anything. Every transaction below that value has finished: its events are committed and visible, or were rolled back. A batch takes the events above the meter's cursor and below the safe point, at most `BatchSize` (10,000) at a time. No in-flight ingest can be skipped, whatever the clocks say, so the aggregator needs no settle delay.

**One cursor per (tenant, meter).** `aggregator_cursors(tenant_id, meter_id, through_xid, through_at)`. A meter created later starts at 0 and backfills, without reprocessing other meters. A meter whose batch fails does not hold the others back. A worker claims a cursor with `FOR UPDATE SKIP LOCKED`, so any number of workers can run. In one transaction, a batch:
- upserts the hourly rollups for each event's original hour (`occurred_at`, FR-AGG-03);
- runs the batch hook (threshold alerts, ADR-0010);
- moves the cursor.

Either all of this commits or none of it does. `through_at` records when the cursor last caught up; the check and the API read it.

**`count`, `sum` and `max` merge exactly; `unique_count` is display only** (FR-AGG-05). Hourly distinct counts cannot be added across hours, so the INV-3 check skips them.

**INV-3 at finalize uses the same transaction IDs, in one `REPEATABLE READ` snapshot.** For each `count`, `sum` and `max` meter on the invoice:
- **(a) Behind:** an event in the invoice window with `ingested_at <= cutoff_at` and `ingest_xid` above the meter's cursor means the invoice counted events the rollups have not seen. Finalize fails with the retryable `409 rollups_behind`, with no alert.
- **(b) Mismatch:** otherwise, the raw events with `ingest_xid` at or below the cursor are aggregated by hour and compared with the rollups for the window. The comparison covers event count, value count, sum and max. Any difference fails finalize with `500 reconciliation_failed`, and the service logs an alert.

Comparing at the cursor, not at `cutoff_at`, means events ingested between the two never cause a false failure. The invoice itself still uses `cutoff_at`.

**A held-back worker warns.** An open transaction anywhere in the Postgres cluster holds the safe point back. While it stays open, no meter's rollups move past it, and finalize answers `rollups_behind`. Once that transaction is older than a minute, the worker logs a warning with its process ID and age, at most once a minute. It never logs the query, which may hold customer data (NFR-06).

## Consequences

- R-1 is resolved for aggregation: no ordering of commits can make the aggregator skip an event. ADR-0009 resolves the invoice side.
- Rollup lag is bounded by the oldest open transaction in the cluster, not only by ingest. A `psql` session left open in a transaction, or a long `pg_dump`, stops the rollups. The warning names its process ID. Operators should set `idle_in_transaction_session_timeout`.
- The warning sees other database users' sessions only if Metra's role has `pg_read_all_stats`.
- The new index adds write cost to ingest. It is re-measured in [docs/benchmarks.md](../benchmarks.md).
