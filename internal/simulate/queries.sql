-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04),
-- except the runner's claims, which serve every tenant.

-- name: DBNow :one
SELECT now()::timestamptz;

-- name: KnownCustomers :many
SELECT external_id FROM customers
WHERE tenant_id = @tenant_id AND external_id = ANY (@ids::text[]);

-- name: SubscribedCustomers :many
-- Customers with a subscription overlapping [from_time, to_time): "all"
-- in a simulation.
SELECT DISTINCT c.external_id
FROM subscriptions s
JOIN customers c ON c.id = s.customer_id AND c.tenant_id = s.tenant_id
WHERE s.tenant_id = @tenant_id
  AND tstzrange(s.starts_at, s.ends_at) && tstzrange(@from_time::timestamptz, @to_time::timestamptz)
ORDER BY c.external_id;

-- name: InsertSimulation :exec
INSERT INTO simulations (id, tenant_id, period_start, candidate_plan_version_id, customer_ids)
VALUES (@id, @tenant_id, @period_start, @candidate_plan_version_id, sqlc.narg('customer_ids')::text[]);

-- name: GetSimulation :one
SELECT s.id, s.period_start, s.candidate_plan_version_id, p.key AS plan_key, v.version, t.currency,
       s.customer_ids, s.status, s.attempts, s.cutoff_at, s.error_code, s.customers, s.skipped,
       s.current_total_minor, s.simulated_total_minor, s.created_at, s.started_at, s.finished_at
FROM simulations s
JOIN tenants t ON t.id = s.tenant_id
JOIN plan_versions v ON v.id = s.candidate_plan_version_id AND v.tenant_id = s.tenant_id
JOIN plans p ON p.id = v.plan_id
WHERE s.tenant_id = @tenant_id AND s.id = @id;

-- name: ListSimulations :many
-- Newest first, by keyset (created_at, id).
SELECT s.id, s.period_start, s.candidate_plan_version_id, p.key AS plan_key, v.version, t.currency,
       s.customer_ids, s.status, s.attempts, s.cutoff_at, s.error_code, s.customers, s.skipped,
       s.current_total_minor, s.simulated_total_minor, s.created_at, s.started_at, s.finished_at
FROM simulations s
JOIN tenants t ON t.id = s.tenant_id
JOIN plan_versions v ON v.id = s.candidate_plan_version_id AND v.tenant_id = s.tenant_id
JOIN plans p ON p.id = v.plan_id
WHERE s.tenant_id = @tenant_id
  AND (sqlc.narg('after_at')::timestamptz IS NULL
       OR (s.created_at, s.id) < (sqlc.narg('after_at')::timestamptz, sqlc.narg('after_id')::uuid))
ORDER BY s.created_at DESC, s.id DESC
LIMIT @lim;

-- name: ListResults :many
SELECT customer_external_id, basis, invoice_id, cutoff_at, current_total_minor, simulated_total_minor, diff_minor
FROM simulation_results
WHERE tenant_id = @tenant_id AND simulation_id = @simulation_id AND customer_external_id > @after::text
ORDER BY customer_external_id
LIMIT @lim;

-- name: FailExhausted :execrows
-- tenant-scope: exempt (the runner serves every tenant)
-- A simulation whose last allowed attempt lost its lease (the runner died)
-- fails instead of running again.
UPDATE simulations
SET status = 'failed', error_code = 'attempts_exhausted', finished_at = now(), lease_until = NULL
WHERE status = 'running' AND lease_until < now() AND attempts >= @max_attempts::int;

-- name: Claim :one
-- tenant-scope: exempt (the runner serves every tenant)
-- Claims the oldest due simulation: queued, or running with a lease that
-- ran out. Two runners never take the same one (SKIP LOCKED). The cutoff
-- is fixed at the first claim (TL-4).
UPDATE simulations s
SET status = 'running',
    attempts = s.attempts + 1,
    lease_until = now() + @lease::interval,
    started_at = coalesce(s.started_at, now()),
    cutoff_at = coalesce(s.cutoff_at, now() - @settle::interval)
FROM (
    SELECT id FROM simulations
    WHERE (status = 'queued' OR (status = 'running' AND lease_until < now()))
      AND attempts < @max_attempts::int
    ORDER BY created_at
    LIMIT 1
    FOR UPDATE SKIP LOCKED
) due
WHERE s.id = due.id
RETURNING s.id, s.tenant_id, s.period_start, s.candidate_plan_version_id, s.customer_ids, s.attempts, s.cutoff_at;

-- name: RenewLease :execrows
UPDATE simulations
SET lease_until = now() + @lease::interval
WHERE tenant_id = @tenant_id AND id = @id AND status = 'running' AND attempts = @attempts;

-- name: Release :execrows
-- Gives a failed attempt back to the queue for the next try.
UPDATE simulations
SET status = 'queued', lease_until = NULL
WHERE tenant_id = @tenant_id AND id = @id AND status = 'running' AND attempts = @attempts;

-- name: Fail :execrows
UPDATE simulations
SET status = 'failed', error_code = @error_code::text, finished_at = now(), lease_until = NULL
WHERE tenant_id = @tenant_id AND id = @id AND status = 'running' AND attempts = @attempts;

-- name: Complete :execrows
UPDATE simulations
SET status = 'succeeded', finished_at = now(), lease_until = NULL,
    customers = @customers::int, skipped = @skipped::int,
    current_total_minor = @current_total_minor::bigint, simulated_total_minor = @simulated_total_minor::bigint
WHERE tenant_id = @tenant_id AND id = @id AND status = 'running' AND attempts = @attempts;

-- name: InsertResults :copyfrom
INSERT INTO simulation_results (
    tenant_id, simulation_id, customer_external_id, basis, invoice_id, cutoff_at,
    current_total_minor, simulated_total_minor, diff_minor
) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9);
