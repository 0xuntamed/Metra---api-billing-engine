-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04,
-- rule 15.2). An exception must carry a "tenant-scope: exempt" comment with a
-- reason; internal/platform/db/tenantscope_test.go enforces this.

-- name: CreateTenant :one
INSERT INTO tenants (id, name, currency)
VALUES ($1, $2, $3)
RETURNING *;

-- name: CreateAPIKey :one
INSERT INTO api_keys (id, tenant_id, name, key_prefix, key_hash)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, tenant_id, name, key_prefix, created_at, revoked_at;

-- name: AuthenticateAPIKey :one
-- tenant-scope: exempt (this lookup is what finds the tenant for a request)
SELECT k.id AS key_id, k.tenant_id
FROM api_keys k
WHERE k.key_hash = $1
  AND k.revoked_at IS NULL;

-- name: ListAPIKeys :many
SELECT id, tenant_id, name, key_prefix, created_at, revoked_at
FROM api_keys
WHERE tenant_id = $1
ORDER BY created_at, id;

-- name: RevokeAPIKey :one
-- Idempotent: revoking a revoked key keeps the first revoked_at.
UPDATE api_keys
SET revoked_at = COALESCE(revoked_at, now())
WHERE tenant_id = $1
  AND id = $2
RETURNING id, tenant_id, name, key_prefix, created_at, revoked_at;

-- name: GetTenant :one
SELECT * FROM tenants
WHERE id = $1;
