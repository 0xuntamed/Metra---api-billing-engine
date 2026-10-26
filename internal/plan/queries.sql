-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04).

-- name: CreatePlan :one
INSERT INTO plans (id, tenant_id, key, name)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetPlan :one
SELECT * FROM plans
WHERE tenant_id = $1 AND key = $2;

-- name: LockPlan :one
-- Serializes version numbering per plan.
SELECT * FROM plans
WHERE tenant_id = $1 AND key = $2
FOR UPDATE;

-- name: NextVersion :one
SELECT (COALESCE(max(version), 0) + 1)::int AS next
FROM plan_versions
WHERE tenant_id = $1 AND plan_id = $2;

-- name: CreatePlanVersion :one
INSERT INTO plan_versions (id, tenant_id, plan_id, version, minimum_commit)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: CreatePriceComponent :exec
INSERT INTO price_components (id, tenant_id, plan_version_id, position, name, meter_id, model, config)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8);

-- name: GetMeterID :one
SELECT id FROM meters
WHERE tenant_id = $1 AND key = $2;

-- name: ListPlanVersions :many
SELECT * FROM plan_versions
WHERE tenant_id = $1 AND plan_id = $2
ORDER BY version;

-- name: GetPlanVersion :one
SELECT * FROM plan_versions
WHERE tenant_id = $1 AND plan_id = $2 AND version = $3;

-- name: GetPlanVersionByID :one
SELECT * FROM plan_versions
WHERE tenant_id = $1 AND id = $2;

-- name: ListPriceComponents :many
SELECT pc.id, pc.position, pc.name, pc.model, pc.config, m.key AS meter_key
FROM price_components pc
LEFT JOIN meters m ON m.id = pc.meter_id
WHERE pc.tenant_id = $1 AND pc.plan_version_id = $2
ORDER BY pc.position;

-- name: PublishPlanVersion :one
-- Draft -> published, once. Returns no row when already published.
UPDATE plan_versions
SET status = 'published', published_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 'draft'
RETURNING *;

-- name: GetCustomerID :one
SELECT id FROM customers
WHERE tenant_id = $1 AND external_id = $2;

-- name: CreateSubscription :one
INSERT INTO subscriptions (id, tenant_id, customer_id, plan_version_id, starts_at, ends_at)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: LockSubscription :one
SELECT * FROM subscriptions
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: EndSubscription :one
UPDATE subscriptions
SET ends_at = $3
WHERE tenant_id = $1 AND id = $2 AND ends_at IS NULL
RETURNING *;

-- name: GetSubscriptionView :one
SELECT s.id, c.external_id AS customer_external_id, p.key AS plan_key, v.version,
       s.plan_version_id, s.starts_at, s.ends_at, s.created_at
FROM subscriptions s
JOIN customers c ON c.id = s.customer_id
JOIN plan_versions v ON v.id = s.plan_version_id
JOIN plans p ON p.id = v.plan_id
WHERE s.tenant_id = $1 AND s.id = $2;

-- name: ListCustomerSubscriptions :many
SELECT s.id, c.external_id AS customer_external_id, p.key AS plan_key, v.version,
       s.plan_version_id, s.starts_at, s.ends_at, s.created_at
FROM subscriptions s
JOIN customers c ON c.id = s.customer_id
JOIN plan_versions v ON v.id = s.plan_version_id
JOIN plans p ON p.id = v.plan_id
WHERE s.tenant_id = $1 AND c.external_id = $2
ORDER BY s.starts_at;

-- name: SubscriptionsInRange :many
-- A customer's subscriptions that overlap [from_time, to_time).
SELECT s.id, s.plan_version_id, s.starts_at, s.ends_at, p.key AS plan_key
FROM subscriptions s
JOIN customers c ON c.id = s.customer_id
JOIN plan_versions v ON v.id = s.plan_version_id
JOIN plans p ON p.id = v.plan_id
WHERE s.tenant_id = @tenant_id
  AND c.external_id = @customer_external_id
  AND tstzrange(s.starts_at, s.ends_at) && tstzrange(@from_time::timestamptz, @to_time::timestamptz)
ORDER BY s.starts_at;

-- name: GetPlanKeyForVersion :one
SELECT p.key FROM plans p
JOIN plan_versions v ON v.plan_id = p.id
WHERE v.tenant_id = $1 AND v.id = $2;

-- name: GetMeterForLimit :one
SELECT id, aggregation FROM meters
WHERE tenant_id = $1 AND key = $2;

-- name: CreatePlanLimit :exec
INSERT INTO plan_limits (plan_version_id, tenant_id, meter_id, soft_limit, hard_limit)
VALUES ($1, $2, $3, $4, $5);

-- name: ListPlanLimits :many
SELECT m.key AS meter_key, pl.soft_limit, pl.hard_limit
FROM plan_limits pl
JOIN meters m ON m.id = pl.meter_id
WHERE pl.tenant_id = $1 AND pl.plan_version_id = $2
ORDER BY m.key;

-- name: ListPlans :many
SELECT * FROM plans
WHERE tenant_id = @tenant_id
ORDER BY key
LIMIT @lim;
