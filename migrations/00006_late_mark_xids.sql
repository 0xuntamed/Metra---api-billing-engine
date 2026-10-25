-- Late marks and finalized invoices record transaction IDs, so a late event
-- an invoice could not see is adjusted later even when its ingest
-- transaction outlived the settle delay (ADR-0009, R-1).
-- Forward only (NFR-09).

-- +goose Up

-- The newest ingest transaction that marked the month.
ALTER TABLE late_periods ADD COLUMN max_xid bigint NOT NULL DEFAULT 0;

-- The oldest transaction still running when finalize computed the invoice.
-- Every ingest transaction below it had finished and was visible, so the
-- invoice saw its events. NULL on drafts.
ALTER TABLE invoices ADD COLUMN frontier_xid bigint;
