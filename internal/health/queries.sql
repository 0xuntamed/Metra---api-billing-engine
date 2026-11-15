-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04).

-- name: DBNow :one
SELECT now()::timestamptz;

-- name: IngestBuckets :many
-- Ingest outcomes summed into buckets of @bucket, from the per-minute rows
-- API processes flush (ADR-0012). Empty buckets are left out.
SELECT date_bin(@bucket::interval, minute, '2000-01-01 00:00:00+00'::timestamptz)::timestamptz AS start,
       sum(accepted)::bigint AS accepted, sum(duplicate)::bigint AS duplicate, sum(conflict)::bigint AS conflict,
       sum(invalid)::bigint AS invalid, sum(late)::bigint AS late
FROM ingest_stats
WHERE tenant_id = @tenant_id AND minute >= @from_time AND minute < @to_time
GROUP BY 1
ORDER BY 1;

-- name: MeterLag :many
-- Per meter: its cursor (ADR-0008), and the events above it, which the
-- aggregator has still to roll up. The lag is the age of the first of
-- those by transaction ID, 0 when none; the count stops at 10,001.
SELECT m.key, c.through_at,
       coalesce(floor(extract(epoch FROM now() - op.ingested_at)), 0)::bigint AS lag_seconds,
       (SELECT count(*) FROM (
            SELECT 1 FROM events e
            WHERE e.tenant_id = m.tenant_id AND e.ingest_xid > coalesce(c.through_xid, 0)
            LIMIT 10001) p)::bigint AS pending
FROM meters m
LEFT JOIN aggregator_cursors c ON c.tenant_id = m.tenant_id AND c.meter_id = m.id
LEFT JOIN LATERAL (
    SELECT e.ingested_at FROM events e
    WHERE e.tenant_id = m.tenant_id AND e.ingest_xid > coalesce(c.through_xid, 0)
    ORDER BY e.ingest_xid
    LIMIT 1
) op ON true
WHERE m.tenant_id = @tenant_id
ORDER BY m.key;

-- name: CheckCounts :one
SELECT count(*) FILTER (WHERE outcome = 'ok')::bigint AS ok,
       count(*) FILTER (WHERE outcome = 'mismatch')::bigint AS mismatch
FROM reconciliation_checks
WHERE tenant_id = @tenant_id AND checked_at >= @since;

-- name: RecentChecks :many
SELECT invoice_id, customer_external_id, period_start, cutoff_at, outcome, detail, checked_at
FROM reconciliation_checks
WHERE tenant_id = @tenant_id
ORDER BY checked_at DESC, id DESC
LIMIT @lim;
