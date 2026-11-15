-- Every query on a tenant-scoped table filters by tenant_id (FR-AUTH-04).

-- name: DBNow :one
-- The database clock: the same clock that sets ingested_at (FR-ING-06).
SELECT clock_timestamp()::timestamptz AS now;

-- name: SnapshotFrontier :one
-- The oldest transaction still running. Every transaction below it has
-- finished, so its events are visible to the queries that follow (ADR-0009).
SELECT pg_snapshot_xmin(pg_current_snapshot())::text::bigint AS frontier;

-- name: LockPeriod :exec
-- Serializes draft and finalize for one customer and period.
SELECT pg_advisory_xact_lock(hashtextextended(@lock_key::text, 0));

-- name: GetLiveInvoiceID :one
SELECT invoice_id FROM live_invoices
WHERE tenant_id = $1 AND customer_id = $2 AND period_start = $3;

-- name: UpsertDraft :one
INSERT INTO invoices (id, tenant_id, customer_id, period_start, period_end, status, currency,
                      cutoff_at, total_minor, content_hash, canonical)
VALUES ($1, $2, $3, $4, $5, 'draft', $6, $7, $8, $9, $10)
ON CONFLICT (tenant_id, customer_id, period_start) WHERE status = 'draft'
DO UPDATE SET currency     = EXCLUDED.currency,
              period_end   = EXCLUDED.period_end,
              cutoff_at    = EXCLUDED.cutoff_at,
              total_minor  = EXCLUDED.total_minor,
              content_hash = EXCLUDED.content_hash,
              canonical    = EXCLUDED.canonical,
              updated_at   = now()
RETURNING id;

-- name: DeleteLines :exec
DELETE FROM invoice_lines
WHERE tenant_id = $1 AND invoice_id = $2;

-- name: InsertLine :exec
INSERT INTO invoice_lines (id, tenant_id, invoice_id, position, kind, description, part_start, part_end,
                           plan_version_id, component_id, meter_key, quantity, prior_quantity,
                           amount_minor, lineage, steps, adjusts_invoice_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17);

-- name: GetInvoice :one
SELECT i.*, c.external_id AS customer_external_id
FROM invoices i
JOIN customers c ON c.id = i.customer_id
WHERE i.tenant_id = $1 AND i.id = $2;

-- name: LockInvoice :one
SELECT id, status, customer_id, period_start, period_end, content_hash, cutoff_at, total_minor
FROM invoices
WHERE tenant_id = $1 AND id = $2
FOR UPDATE;

-- name: ListLines :many
SELECT * FROM invoice_lines
WHERE tenant_id = $1 AND invoice_id = $2
ORDER BY position;

-- name: GetLine :one
SELECT * FROM invoice_lines
WHERE tenant_id = $1 AND invoice_id = $2 AND id = $3;

-- name: FinalizeInvoice :exec
UPDATE invoices
SET status = 'finalized', finalized_at = $3, cutoff_at = $4, total_minor = $5,
    content_hash = $6, canonical = $7, frontier_xid = $8, updated_at = now()
WHERE tenant_id = $1 AND id = $2 AND status = 'draft';

-- name: ClaimPeriod :execrows
INSERT INTO live_invoices (tenant_id, customer_id, period_start, invoice_id)
VALUES ($1, $2, $3, $4)
ON CONFLICT DO NOTHING;

-- name: InsertVoid :execrows
INSERT INTO invoice_voids (invoice_id, tenant_id, voided_at, reason, content_hash)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (invoice_id) DO NOTHING;

-- name: GetVoid :one
SELECT * FROM invoice_voids
WHERE tenant_id = $1 AND invoice_id = $2;

-- name: ReleaseClaim :exec
DELETE FROM live_invoices
WHERE tenant_id = $1 AND invoice_id = $2;

-- name: ListCustomerInvoices :many
SELECT i.id, i.period_start, i.period_end, i.status, i.currency, i.total_minor, i.content_hash,
       i.created_at, i.finalized_at, (v.invoice_id IS NOT NULL)::bool AS voided
FROM invoices i
JOIN customers c ON c.id = i.customer_id
LEFT JOIN invoice_voids v ON v.invoice_id = i.id
WHERE i.tenant_id = $1 AND c.external_id = $2
ORDER BY i.period_start DESC, i.created_at DESC;

-- name: ListLatePeriods :many
-- Marked months before period that no finalized, non-voided invoice of the
-- customer, for that month or later, has fully seen. Each of those billed
-- the month, or checked it for adjustments, at its cutoff. It saw every
-- marked event when the latest was ingested by its cutoff (last_seen) and
-- its ingest transaction was below the invoice's frontier, so it had
-- committed (max_xid). Settled months are skipped, so month-end stragglers
-- cost nothing after the month's own invoice (ADR-0009).
SELECT lp.period_start FROM late_periods lp
WHERE lp.tenant_id = @tenant_id AND lp.customer_external_id = @customer_external_id
  AND lp.period_start < @before
  AND NOT EXISTS (
      SELECT 1 FROM invoices i
      JOIN customers c ON c.id = i.customer_id
      WHERE i.tenant_id = @tenant_id AND c.tenant_id = @tenant_id
        AND c.external_id = lp.customer_external_id
        AND i.period_start >= lp.period_start
        AND i.status = 'finalized'
        AND NOT EXISTS (SELECT 1 FROM invoice_voids v WHERE v.tenant_id = @tenant_id AND v.invoice_id = i.id)
        AND lp.last_seen <= i.cutoff_at
        AND lp.max_xid < coalesce(i.frontier_xid, 0)
  )
ORDER BY lp.period_start;

-- name: ListBilledAdjustments :many
-- Adjustment lines already billed against an invoice: on finalized,
-- non-voided invoices only. Drafts bill nothing.
SELECT l.* FROM invoice_lines l
JOIN invoices i ON i.id = l.invoice_id
WHERE l.tenant_id = $1 AND l.adjusts_invoice_id = $2
  AND i.status = 'finalized'
  AND NOT EXISTS (SELECT 1 FROM invoice_voids v WHERE v.invoice_id = i.id)
ORDER BY i.finalized_at, l.position;

-- name: LiveAdjustmentsExist :one
SELECT EXISTS (
    SELECT 1 FROM invoice_lines l
    JOIN invoices i ON i.id = l.invoice_id
    WHERE l.tenant_id = $1 AND l.adjusts_invoice_id = $2
      AND i.status = 'finalized'
      AND NOT EXISTS (SELECT 1 FROM invoice_voids v WHERE v.invoice_id = i.id)
) AS adjusted;

-- name: InsertReconciliationCheck :exec
-- The outcome of an INV-3 check at finalize, for the health view
-- (FR-UI-06). Written outside the finalize transaction.
INSERT INTO reconciliation_checks (id, tenant_id, invoice_id, customer_external_id, period_start, cutoff_at, outcome, detail)
VALUES (@id, @tenant_id, @invoice_id, @customer_external_id, @period_start, @cutoff_at, @outcome, sqlc.narg('detail'));
