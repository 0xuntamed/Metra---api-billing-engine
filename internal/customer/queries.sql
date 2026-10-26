-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04).

-- name: CreateCustomer :one
INSERT INTO customers (id, tenant_id, external_id, name)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetCustomer :one
SELECT *
FROM customers
WHERE tenant_id = $1
  AND external_id = $2;

-- name: ListCustomers :many
-- By external ID, after a keyset position.
SELECT *
FROM customers
WHERE tenant_id = @tenant_id
  AND external_id > @after::text
ORDER BY external_id
LIMIT @lim;
