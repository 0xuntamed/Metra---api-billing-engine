-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04).

-- name: DBNow :one
SELECT clock_timestamp()::timestamptz AS now;

-- name: ForceCustomPlans :exec
-- For the rest of the transaction, plan every query with its real values.
-- A cached generic plan does not know the cursor, so it can pick the
-- (customer, occurred_at) index and filter a customer's whole month instead
-- of reading the few events past the cursor (measured: 124 ms against
-- 0.07 ms at 20,000 events, docs/benchmarks.md).
SET LOCAL plan_cache_mode = force_custom_plan;

-- name: CursorXID :one
SELECT through_xid FROM aggregator_cursors
WHERE tenant_id = $1 AND meter_id = $2;

-- name: RollupTotals :one
-- A customer's usage of a meter from its rollups over [from_time, to_time).
SELECT coalesce(sum(event_count), 0)::bigint AS event_count,
       coalesce(sum(sum_value), 0)::numeric AS sum_value,
       coalesce(max(max_value), 0)::numeric AS max_value
FROM meter_rollups
WHERE tenant_id = @tenant_id AND meter_id = @meter_id
  AND customer_external_id = @customer_external_id
  AND hour >= @from_time AND hour < @to_time;

-- name: RecentDelta :one
-- Usage the rollups have not seen yet: events past the meter's cursor
-- (FR-LIM-03). The (tenant_id, ingest_xid) index keeps this slice small.
SELECT count(*)::bigint AS event_count,
       coalesce(sum(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                         THEN (e.properties -> @value_property::text)::numeric END), 0)::numeric AS sum_value,
       coalesce(max(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                         THEN (e.properties -> @value_property::text)::numeric END), 0)::numeric AS max_value
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.ingest_xid > @after_xid
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time AND e.occurred_at < @to_time
  AND (coalesce(cardinality(@filter_sets::jsonb[]), 0) = 0 OR e.properties @> ANY (@filter_sets::jsonb[]));

-- name: CustomerLimitsAt :one
-- The limits on a meter in the plan version a customer is subscribed to at
-- a moment.
SELECT pl.soft_limit, pl.hard_limit
FROM plan_limits pl
JOIN subscriptions s ON s.plan_version_id = pl.plan_version_id AND s.tenant_id = pl.tenant_id
JOIN customers c ON c.id = s.customer_id
WHERE pl.tenant_id = @tenant_id AND pl.meter_id = @meter_id
  AND c.external_id = @customer_external_id
  AND s.starts_at <= @at AND (s.ends_at IS NULL OR s.ends_at > @at);

-- name: MeterLimitsAt :many
-- The customers in an aggregator batch with a limit on its meter at a
-- moment. Usage only grows when a customer's events are rolled up, so the
-- batch's own customers are the only ones that can cross a threshold.
SELECT c.external_id AS customer_external_id, pl.soft_limit, pl.hard_limit
FROM (
    SELECT DISTINCT e.customer_external_id FROM events e
    WHERE e.tenant_id = @tenant_id AND e.ingest_xid > @after_xid AND e.ingest_xid <= @upto_xid
      AND e.event_type = @event_type
) touched
JOIN customers c ON c.tenant_id = @tenant_id AND c.external_id = touched.customer_external_id
JOIN subscriptions s ON s.tenant_id = @tenant_id AND s.customer_id = c.id
JOIN plan_limits pl ON pl.tenant_id = @tenant_id AND pl.plan_version_id = s.plan_version_id
WHERE pl.meter_id = @meter_id
  AND s.starts_at <= @at AND (s.ends_at IS NULL OR s.ends_at > @at);

-- name: RecordThreshold :execrows
-- Returns 1 the first time a level is reached in a month, 0 after.
INSERT INTO threshold_alerts (tenant_id, customer_external_id, meter_id, period_start, level)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT DO NOTHING;

-- name: UsageSeries :many
-- Usage over time from rollups, in hour or day buckets.
SELECT date_trunc(@granularity::text, r.hour, 'UTC')::timestamptz AS bucket,
       sum(r.event_count)::bigint AS event_count,
       coalesce(sum(r.sum_value), 0)::numeric AS sum_value,
       coalesce(max(r.max_value), 0)::numeric AS max_value,
       coalesce(max(r.unique_count), 0)::bigint AS unique_count
FROM meter_rollups r
WHERE r.tenant_id = @tenant_id AND r.meter_id = @meter_id
  AND r.customer_external_id = @customer_external_id
  AND r.hour >= @from_time AND r.hour < @to_time
GROUP BY 1
ORDER BY 1;
