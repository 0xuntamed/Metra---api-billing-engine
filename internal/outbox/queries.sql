-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04).

-- name: InsertMessage :exec
INSERT INTO outbox_messages (id, tenant_id, event_type, body)
VALUES ($1, $2, $3, $4);

-- name: FanOut :execrows
-- One delivery per enabled endpoint of the tenant that subscribed to the
-- event type, created with the message (FR-WHK-02).
INSERT INTO webhook_deliveries (message_id, endpoint_id, tenant_id)
SELECT @message_id::uuid, w.id, w.tenant_id
FROM webhook_endpoints w
WHERE w.tenant_id = @tenant_id
  AND w.disabled_at IS NULL
  AND @event_type::text = ANY (w.events);

-- name: ClaimDeliveries :many
-- tenant-scope: exempt (the dispatcher serves every tenant)
-- Claims due deliveries with a lease: they are not due again until the
-- lease runs out, so a dispatcher that dies mid-request is retried
-- (at least once, FR-WHK-03), and two dispatchers never send the same
-- attempt (SKIP LOCKED). Deliveries to a disabled endpoint stay pending
-- and are never sent.
UPDATE webhook_deliveries d
SET next_attempt_at = @lease_until::timestamptz,
    attempts = d.attempts + 1
FROM (
    SELECT wd.message_id, wd.endpoint_id FROM webhook_deliveries wd
    JOIN webhook_endpoints w ON w.id = wd.endpoint_id AND w.tenant_id = wd.tenant_id
    WHERE wd.delivered_at IS NULL AND wd.failed_at IS NULL AND wd.next_attempt_at <= now()
      AND w.disabled_at IS NULL
    ORDER BY wd.next_attempt_at
    LIMIT @batch_size
    FOR UPDATE OF wd SKIP LOCKED
) due
WHERE d.message_id = due.message_id AND d.endpoint_id = due.endpoint_id
RETURNING d.message_id, d.endpoint_id, d.tenant_id, d.attempts;

-- name: GetDelivery :one
SELECT m.event_type, m.body, e.url, e.secret
FROM outbox_messages m
JOIN webhook_endpoints e ON e.id = @endpoint_id AND e.tenant_id = @tenant_id
WHERE m.tenant_id = @tenant_id AND m.id = @message_id;

-- name: MarkDelivered :exec
UPDATE webhook_deliveries
SET delivered_at = now(), last_status = @last_status, last_error = NULL
WHERE tenant_id = @tenant_id AND message_id = @message_id AND endpoint_id = @endpoint_id;

-- name: MarkAttemptFailed :exec
UPDATE webhook_deliveries
SET next_attempt_at = @next_attempt_at,
    last_status     = sqlc.narg('last_status'),
    last_error      = @last_error,
    failed_at       = CASE WHEN @give_up::bool THEN now() END
WHERE tenant_id = @tenant_id AND message_id = @message_id AND endpoint_id = @endpoint_id;

-- name: ListDeliveries :many
SELECT message_id, endpoint_id, attempts, delivered_at, failed_at, last_status, last_error
FROM webhook_deliveries
WHERE tenant_id = $1
ORDER BY message_id, endpoint_id;

-- name: CreateEndpoint :one
INSERT INTO webhook_endpoints (id, tenant_id, url, secret, events)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, url, events, created_at, disabled_at;

-- name: ListEndpoints :many
SELECT id, url, events, created_at, disabled_at
FROM webhook_endpoints
WHERE tenant_id = $1
ORDER BY created_at, id;

-- name: DisableEndpoint :one
UPDATE webhook_endpoints
SET disabled_at = coalesce(disabled_at, now())
WHERE tenant_id = $1 AND id = $2
RETURNING id, url, events, created_at, disabled_at;
