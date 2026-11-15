-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04).

-- name: InsertEventKeys :many
-- Claims dedup keys (FR-ING-03). The caller passes the arrays sorted by
-- event_id, so two overlapping batches take row locks in the same order and
-- cannot deadlock. Returns only the keys this call inserted.
INSERT INTO event_keys (tenant_id, event_id, event_uuid, occurred_at, payload_hash)
SELECT @tenant_id::uuid,
       unnest(@event_ids::text[]),
       unnest(@event_uuids::uuid[]),
       unnest(@occurred_ats::timestamptz[]),
       unnest(@payload_hashes::bytea[])
ON CONFLICT (tenant_id, event_id) DO NOTHING
RETURNING event_id;

-- name: GetEventKeyHashes :many
SELECT event_id, payload_hash
FROM event_keys
WHERE tenant_id = @tenant_id
  AND event_id = ANY (@event_ids::text[]);

-- name: InsertEvents :exec
-- ingested_at is left to its database default (FR-ING-06).
INSERT INTO events (id, tenant_id, event_id, customer_external_id, event_type,
                    occurred_at, properties, payload_hash)
SELECT unnest(@ids::uuid[]),
       @tenant_id::uuid,
       unnest(@event_ids::text[]),
       unnest(@customer_external_ids::text[]),
       unnest(@event_types::text[]),
       unnest(@occurred_ats::timestamptz[]),
       unnest(@properties::text[])::jsonb,
       unnest(@payload_hashes::bytea[]);

-- name: ListEvents :many
-- Keyset paging in (occurred_at, id) order. The first page passes the
-- window start and the nil UUID as the "after" position.
SELECT id, event_id, customer_external_id, event_type, occurred_at, ingested_at, properties
FROM events
WHERE tenant_id = @tenant_id
  AND customer_external_id = @customer_external_id
  AND occurred_at >= @from_time
  AND occurred_at < @to_time
  AND (occurred_at, id) > (@after_occurred_at::timestamptz, @after_id::uuid)
ORDER BY occurred_at, id
LIMIT @page_limit;

-- name: MarkLatePeriods :exec
-- Section 9.3, ADR-0009: record each month that has already ended when one
-- of its events arrives, in the ingest transaction, with the latest ingest
-- time and transaction ID. Drafts and finalizes adjust a marked month
-- unless an invoice has already seen all its events. Marking does not wait
-- for the month's invoice to be finalized: an event ingested after the
-- invoice's cutoff but before its finalize commits would then be in
-- neither. A finalized month is marked too, whatever the clock says.
INSERT INTO late_periods (tenant_id, customer_external_id, period_start, late_events, last_seen, max_xid)
SELECT @tenant_id::uuid, l.customer_external_id, l.period_start, count(*), now(), pg_current_xact_id()::text::bigint
FROM (
    SELECT e.customer_external_id, date_trunc('month', e.occurred_at, 'UTC') AS period_start
    FROM (SELECT unnest(@customer_external_ids::text[]) AS customer_external_id,
                 unnest(@occurred_ats::timestamptz[]) AS occurred_at) e
) l
WHERE l.period_start < date_trunc('month', now(), 'UTC')
   OR EXISTS (
       SELECT 1 FROM customers c
       JOIN live_invoices li ON li.tenant_id = c.tenant_id AND li.customer_id = c.id
       WHERE c.tenant_id = @tenant_id AND c.external_id = l.customer_external_id
         AND li.period_start = l.period_start
   )
GROUP BY l.customer_external_id, l.period_start
ON CONFLICT (tenant_id, customer_external_id, period_start)
DO UPDATE SET late_events = late_periods.late_events + EXCLUDED.late_events,
              last_seen = greatest(late_periods.last_seen, EXCLUDED.last_seen),
              max_xid = greatest(late_periods.max_xid, EXCLUDED.max_xid);

-- name: AddIngestStats :exec
-- ADR-0012: adds one process's counts since its last flush. Additive, so
-- any number of API processes can flush into the same rows.
INSERT INTO ingest_stats (tenant_id, minute, accepted, duplicate, conflict, invalid, late)
SELECT unnest(@tenant_ids::uuid[]), unnest(@minutes::timestamptz[]), unnest(@accepted::bigint[]),
       unnest(@duplicate::bigint[]), unnest(@conflict::bigint[]), unnest(@invalid::bigint[]), unnest(@late::bigint[])
ON CONFLICT (tenant_id, minute)
DO UPDATE SET accepted  = ingest_stats.accepted + EXCLUDED.accepted,
              duplicate = ingest_stats.duplicate + EXCLUDED.duplicate,
              conflict  = ingest_stats.conflict + EXCLUDED.conflict,
              invalid   = ingest_stats.invalid + EXCLUDED.invalid,
              late      = ingest_stats.late + EXCLUDED.late;
