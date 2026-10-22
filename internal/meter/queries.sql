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
--   * filters {"prop": [allowed, ...]}: every listed property must be
--     present and equal one of its allowed values (FR-MTR-03). The filter is
--     a query parameter, never spliced into SQL.
-- Value rules (FR-MTR-05): an event missing value_property is
-- ignored_missing; a present value of the wrong JSON type is
-- ignored_invalid. sum and max take JSON numbers only; unique_count takes
-- strings, numbers, and booleans. CASE guards every cast.

-- name: AggregateCount :one
SELECT count(*)::bigint AS matched
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time
  AND e.occurred_at < @to_time
  AND (sqlc.narg('cutoff')::timestamptz IS NULL OR e.ingested_at <= sqlc.narg('cutoff')::timestamptz)
  AND NOT EXISTS (
      SELECT 1 FROM jsonb_each(@filters::jsonb) AS f (prop, allowed)
      WHERE NOT (f.allowed @> jsonb_build_array(e.properties -> f.prop)));

-- name: AggregateSum :one
SELECT
    COALESCE(sum(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                      THEN (e.properties ->> @value_property::text)::numeric END), 0)::numeric AS value,
    count(*) FILTER (WHERE jsonb_typeof(e.properties -> @value_property::text) = 'number')::bigint AS matched,
    count(*) FILTER (WHERE e.properties -> @value_property::text IS NULL)::bigint AS ignored_missing,
    count(*) FILTER (WHERE jsonb_typeof(e.properties -> @value_property::text) <> 'number')::bigint AS ignored_invalid
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time
  AND e.occurred_at < @to_time
  AND (sqlc.narg('cutoff')::timestamptz IS NULL OR e.ingested_at <= sqlc.narg('cutoff')::timestamptz)
  AND NOT EXISTS (
      SELECT 1 FROM jsonb_each(@filters::jsonb) AS f (prop, allowed)
      WHERE NOT (f.allowed @> jsonb_build_array(e.properties -> f.prop)));

-- name: AggregateMax :one
SELECT
    COALESCE(max(CASE WHEN jsonb_typeof(e.properties -> @value_property::text) = 'number'
                      THEN (e.properties ->> @value_property::text)::numeric END), 0)::numeric AS value,
    count(*) FILTER (WHERE jsonb_typeof(e.properties -> @value_property::text) = 'number')::bigint AS matched,
    count(*) FILTER (WHERE e.properties -> @value_property::text IS NULL)::bigint AS ignored_missing,
    count(*) FILTER (WHERE jsonb_typeof(e.properties -> @value_property::text) <> 'number')::bigint AS ignored_invalid
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time
  AND e.occurred_at < @to_time
  AND (sqlc.narg('cutoff')::timestamptz IS NULL OR e.ingested_at <= sqlc.narg('cutoff')::timestamptz)
  AND NOT EXISTS (
      SELECT 1 FROM jsonb_each(@filters::jsonb) AS f (prop, allowed)
      WHERE NOT (f.allowed @> jsonb_build_array(e.properties -> f.prop)));

-- name: AggregateUniqueCount :one
SELECT
    count(DISTINCT CASE WHEN jsonb_typeof(e.properties -> @value_property::text) IN ('string', 'number', 'boolean')
                        THEN e.properties -> @value_property::text END)::numeric AS value,
    count(*) FILTER (WHERE jsonb_typeof(e.properties -> @value_property::text) IN ('string', 'number', 'boolean'))::bigint AS matched,
    count(*) FILTER (WHERE e.properties -> @value_property::text IS NULL)::bigint AS ignored_missing,
    count(*) FILTER (WHERE jsonb_typeof(e.properties -> @value_property::text) NOT IN ('string', 'number', 'boolean'))::bigint AS ignored_invalid
FROM events e
WHERE e.tenant_id = @tenant_id
  AND e.customer_external_id = @customer_external_id
  AND e.event_type = @event_type
  AND e.occurred_at >= @from_time
  AND e.occurred_at < @to_time
  AND (sqlc.narg('cutoff')::timestamptz IS NULL OR e.ingested_at <= sqlc.narg('cutoff')::timestamptz)
  AND NOT EXISTS (
      SELECT 1 FROM jsonb_each(@filters::jsonb) AS f (prop, allowed)
      WHERE NOT (f.allowed @> jsonb_build_array(e.properties -> f.prop)));
