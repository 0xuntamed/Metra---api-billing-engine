-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04).

-- name: CreateMeter :one
INSERT INTO meters (id, tenant_id, key, event_type, aggregation, value_property, filters)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: ListMeters :many
SELECT *
FROM meters
WHERE tenant_id = $1
ORDER BY key;

-- name: GetMeter :one
SELECT *
FROM meters
WHERE tenant_id = $1
  AND key = $2;

-- Aggregations (FR-MTR-02). All four share the same event selection:
--   * one customer and event type, occurred_at in [from_time, to_time)
--   * optional cutoff: only events with ingested_at <= cutoff (TL-4)
--   * filters (FR-MTR-03): filter_sets holds every combination of one
--     allowed value per filtered property, as JSON objects; an event matches
--     when its properties contain one of them. Empty means no filter. The
--     filter is a query parameter, never spliced into SQL.
-- Value rules (FR-MTR-05): an event missing value_property is
-- ignored_missing; a present value of the wrong JSON type (JSON null
-- included) is ignored_invalid. sum and max take JSON numbers only;
-- unique_count takes strings, numbers, and booleans. CASE guards every cast.
-- The shapes are tuned for 10M-event windows (ADR-0005): one containment
-- check per row for filters, counts derived from count(expr) instead of
-- FILTER clauses, and GROUP BY instead of count(DISTINCT).

-- name: AggregateCount :one
SELECT count(*)::bigint AS matched
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time
  AND e.occurred_at < @to_time
  AND (sqlc.narg('cutoff')::timestamptz IS NULL OR e.ingested_at <= sqlc.narg('cutoff')::timestamptz)
  AND (coalesce(cardinality(@filter_sets::jsonb[]), 0) = 0 OR e.properties @> ANY (@filter_sets::jsonb[]));

-- name: AggregateSum :one
SELECT
    COALESCE(sum(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                      THEN (e.properties -> @value_property::text)::numeric END), 0)::numeric AS value,
    count(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number' THEN 1 END)::bigint AS matched,
    (count(*) - count(e.properties -> @value_property::text))::bigint AS ignored_missing,
    (count(e.properties -> @value_property::text)
     - count(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number' THEN 1 END))::bigint AS ignored_invalid
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time
  AND e.occurred_at < @to_time
  AND (sqlc.narg('cutoff')::timestamptz IS NULL OR e.ingested_at <= sqlc.narg('cutoff')::timestamptz)
  AND (coalesce(cardinality(@filter_sets::jsonb[]), 0) = 0 OR e.properties @> ANY (@filter_sets::jsonb[]));

-- name: AggregateMax :one
SELECT
    COALESCE(max(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                      THEN (e.properties -> @value_property::text)::numeric END), 0)::numeric AS value,
    count(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number' THEN 1 END)::bigint AS matched,
    (count(*) - count(e.properties -> @value_property::text))::bigint AS ignored_missing,
    (count(e.properties -> @value_property::text)
     - count(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number' THEN 1 END))::bigint AS ignored_invalid
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time
  AND e.occurred_at < @to_time
  AND (sqlc.narg('cutoff')::timestamptz IS NULL OR e.ingested_at <= sqlc.narg('cutoff')::timestamptz)
  AND (coalesce(cardinality(@filter_sets::jsonb[]), 0) = 0 OR e.properties @> ANY (@filter_sets::jsonb[]));

-- name: AggregateUniqueCount :one
-- One jsonb lookup per event: group events by value (NULL = missing), then
-- count the groups. A parallel hash aggregate, unlike count(DISTINCT).
SELECT
    count(*) FILTER (WHERE jsonb_typeof(g.v) IN ('string', 'number', 'boolean'))::numeric AS value,
    COALESCE(sum(g.n) FILTER (WHERE jsonb_typeof(g.v) IN ('string', 'number', 'boolean')), 0)::bigint AS matched,
    COALESCE(sum(g.n) FILTER (WHERE g.v IS NULL), 0)::bigint AS ignored_missing,
    COALESCE(sum(g.n) FILTER (WHERE jsonb_typeof(g.v) NOT IN ('string', 'number', 'boolean')), 0)::bigint AS ignored_invalid
FROM (
    SELECT e.properties -> @value_property::text AS v, count(*) AS n
    FROM events e
    WHERE e.tenant_id = @tenant_id
      AND e.customer_external_id = @customer_external_id
      AND e.event_type = @event_type
      AND e.occurred_at >= @from_time
      AND e.occurred_at < @to_time
      AND (sqlc.narg('cutoff')::timestamptz IS NULL OR e.ingested_at <= sqlc.narg('cutoff')::timestamptz)
      AND (coalesce(cardinality(@filter_sets::jsonb[]), 0) = 0 OR e.properties @> ANY (@filter_sets::jsonb[]))
    GROUP BY 1
) g;

-- name: ListWindowEvents :many
-- The events an aggregation selects, paged in (occurred_at, id) order. It
-- shares every condition with the Aggregate* queries, so explain lists
-- exactly the events behind a line (FR-EXP-02).
SELECT e.id, e.event_id, e.event_type, e.occurred_at, e.ingested_at, e.properties
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time
  AND e.occurred_at < @to_time
  AND (sqlc.narg('cutoff')::timestamptz IS NULL OR e.ingested_at <= sqlc.narg('cutoff')::timestamptz)
  AND (coalesce(cardinality(@filter_sets::jsonb[]), 0) = 0 OR e.properties @> ANY (@filter_sets::jsonb[]))
  AND (e.occurred_at, e.id) > (@after_occurred_at::timestamptz, @after_id::uuid)
ORDER BY e.occurred_at, e.id
LIMIT @page_limit;
