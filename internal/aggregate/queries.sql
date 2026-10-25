-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04).

-- name: EnsureCursors :exec
-- One cursor per meter; a new meter starts at 0 and backfills.
INSERT INTO aggregator_cursors (tenant_id, meter_id)
SELECT m.tenant_id, m.id FROM meters m
ON CONFLICT DO NOTHING;

-- name: ListCursors :many
-- tenant-scope: exempt (the worker serves every tenant)
SELECT tenant_id, meter_id FROM aggregator_cursors
ORDER BY updated_at;

-- name: SafeFrontier :one
-- Every transaction ID below frontier has finished, so its rows are
-- committed and visible, or were rolled back (ADR-0008). Read it before the
-- transaction writes anything.
SELECT pg_snapshot_xmin(pg_current_snapshot())::text::bigint AS frontier,
       clock_timestamp()::timestamptz AS at;

-- name: OldestOpenTransaction :one
-- The oldest other transaction holding a transaction ID. Until it ends, the
-- safe frontier cannot pass it (ADR-0008). Sessions of other database users
-- are visible only to roles with pg_read_all_stats.
SELECT pid::int4 AS pid,
       extract(epoch FROM clock_timestamp() - xact_start)::float8 AS age_seconds
FROM pg_catalog.pg_stat_activity
WHERE backend_xid IS NOT NULL AND xact_start IS NOT NULL AND pid <> pg_backend_pid()
ORDER BY xact_start
LIMIT 1;

-- name: ClaimCursor :one
-- SKIP LOCKED: another worker on this meter means nothing to do here.
SELECT through_xid, through_at FROM aggregator_cursors
WHERE tenant_id = $1 AND meter_id = $2
FOR UPDATE SKIP LOCKED;

-- name: BatchUpperXID :one
-- Bounds a batch: the transaction ID of the next unprocessed event after
-- batch_size of them. All events of that transaction join the batch.
SELECT ingest_xid FROM events
WHERE tenant_id = @tenant_id AND ingest_xid > @after_xid AND ingest_xid < @frontier
ORDER BY ingest_xid
OFFSET @batch_size LIMIT 1;

-- name: RollupBatch :exec
-- Adds a batch of events to the hourly rollups of a count, sum, or max
-- meter. A late event lands in its original hour (FR-AGG-03); counts and
-- sums add, maxima take the greater (FR-AGG-05).
INSERT INTO meter_rollups (tenant_id, meter_id, customer_external_id, hour, event_count, value_count, sum_value, max_value)
SELECT @tenant_id::uuid, @meter_id::uuid, e.customer_external_id, date_trunc('hour', e.occurred_at, 'UTC'),
       count(*),
       count(*) FILTER (WHERE @value_property::text = '' OR jsonb_typeof(e.properties -> @value_property::text) = 'number'),
       sum(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                THEN (e.properties -> @value_property::text)::numeric END),
       max(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                THEN (e.properties -> @value_property::text)::numeric END)
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.ingest_xid > @after_xid AND e.ingest_xid <= @upto_xid
  AND e.event_type = @event_type
  AND (coalesce(cardinality(@filter_sets::jsonb[]), 0) = 0 OR e.properties @> ANY (@filter_sets::jsonb[]))
GROUP BY e.customer_external_id, date_trunc('hour', e.occurred_at, 'UTC')
ON CONFLICT (tenant_id, meter_id, customer_external_id, hour) DO UPDATE SET
    event_count = meter_rollups.event_count + EXCLUDED.event_count,
    value_count = meter_rollups.value_count + EXCLUDED.value_count,
    sum_value   = CASE WHEN meter_rollups.sum_value IS NULL THEN EXCLUDED.sum_value
                       WHEN EXCLUDED.sum_value IS NULL THEN meter_rollups.sum_value
                       ELSE meter_rollups.sum_value + EXCLUDED.sum_value END,
    max_value   = GREATEST(meter_rollups.max_value, EXCLUDED.max_value);

-- name: RollupUniqueHours :exec
-- Distinct values cannot be added up, so for a unique_count meter the hours
-- a batch touched are recounted from all their events (display only,
-- FR-AGG-05).
INSERT INTO meter_rollups (tenant_id, meter_id, customer_external_id, hour, event_count, value_count, unique_count)
SELECT @tenant_id::uuid, @meter_id::uuid, e.customer_external_id, t.hour,
       count(*),
       count(*) FILTER (WHERE jsonb_typeof(e.properties -> @value_property::text) IN ('string', 'number', 'boolean')),
       count(DISTINCT e.properties -> @value_property::text)
           FILTER (WHERE jsonb_typeof(e.properties -> @value_property::text) IN ('string', 'number', 'boolean'))
FROM (
    SELECT DISTINCT b.customer_external_id, date_trunc('hour', b.occurred_at, 'UTC') AS hour
    FROM events b
    WHERE b.tenant_id = @tenant_id AND b.ingest_xid > @after_xid AND b.ingest_xid <= @upto_xid
      AND b.event_type = @event_type
) t
JOIN events e ON e.tenant_id = @tenant_id
             AND e.customer_external_id = t.customer_external_id
             AND e.occurred_at >= t.hour AND e.occurred_at < t.hour + interval '1 hour'
WHERE e.event_type = @event_type
  AND e.ingest_xid <= @upto_xid
  AND (coalesce(cardinality(@filter_sets::jsonb[]), 0) = 0 OR e.properties @> ANY (@filter_sets::jsonb[]))
GROUP BY e.customer_external_id, t.hour
ON CONFLICT (tenant_id, meter_id, customer_external_id, hour) DO UPDATE SET
    event_count  = EXCLUDED.event_count,
    value_count  = EXCLUDED.value_count,
    unique_count = EXCLUDED.unique_count;

-- name: AdvanceCursor :exec
UPDATE aggregator_cursors
SET through_xid = @through_xid, through_at = @through_at, updated_at = now()
WHERE tenant_id = @tenant_id AND meter_id = @meter_id;

-- name: GetCursor :one
SELECT through_xid, through_at FROM aggregator_cursors
WHERE tenant_id = $1 AND meter_id = $2;

-- name: ForceCustomPlans :exec
-- For the rest of the transaction, plan every query with its real values.
-- A cached generic plan does not know the cursor, so it can pick the
-- (customer, occurred_at) index and filter a customer's whole month instead
-- of reading the few events past the cursor (measured: 124 ms against
-- 0.07 ms at 20,000 events, docs/benchmarks.md).
SET LOCAL plan_cache_mode = force_custom_plan;

-- name: UnrolledEventsExist :one
-- INV-3a: did the invoice count events this meter's rollups have not seen?
SELECT EXISTS (
    SELECT 1 FROM events e
    WHERE e.tenant_id = @tenant_id
      AND e.ingest_xid > @through_xid
      AND e.customer_external_id = @customer_external_id
      AND e.event_type = @event_type
      AND e.occurred_at >= @from_time AND e.occurred_at < @to_time
      AND e.ingested_at <= @cutoff
) AS behind;

-- name: RawHourly :many
-- INV-3b: the raw side of the check, exactly what the rollups should hold.
SELECT date_trunc('hour', e.occurred_at, 'UTC')::timestamptz AS hour,
       count(*)::bigint AS event_count,
       (count(*) FILTER (WHERE @value_property::text = '' OR jsonb_typeof(e.properties -> @value_property::text) = 'number'))::bigint AS value_count,
       coalesce(sum(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                THEN (e.properties -> @value_property::text)::numeric END), 0)::numeric AS sum_value,
       coalesce(max(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                THEN (e.properties -> @value_property::text)::numeric END), 0)::numeric AS max_value
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time AND e.occurred_at < @to_time
  AND e.ingest_xid <= @through_xid
  AND (coalesce(cardinality(@filter_sets::jsonb[]), 0) = 0 OR e.properties @> ANY (@filter_sets::jsonb[]))
GROUP BY 1
ORDER BY 1;

-- name: RollupHourly :many
SELECT hour, event_count, value_count, sum_value, max_value, unique_count
FROM meter_rollups
WHERE tenant_id = @tenant_id AND meter_id = @meter_id
  AND customer_external_id = @customer_external_id
  AND hour >= @from_time AND hour < @to_time
ORDER BY hour;
