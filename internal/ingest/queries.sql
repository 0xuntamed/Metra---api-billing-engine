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
