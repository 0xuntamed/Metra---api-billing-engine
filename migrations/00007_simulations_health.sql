-- +goose Up
-- Phase 5: the pricing simulator (FR-SIM-*, ADR-0011) and the records the
-- dashboard's health view reads (FR-UI-06, ADR-0012).

-- A simulation re-rates a period's real usage under a candidate plan
-- version. The worker runs it (status queued -> running -> succeeded or
-- failed) and writes every result in one transaction at the end.
CREATE TABLE simulations (
    id                        uuid        PRIMARY KEY,
    tenant_id                 uuid        NOT NULL REFERENCES tenants (id),
    period_start              timestamptz NOT NULL,
    candidate_plan_version_id uuid        NOT NULL REFERENCES plan_versions (id),
    -- NULL means every customer with a subscription in the period.
    customer_ids              text[],
    status                    text        NOT NULL DEFAULT 'queued'
        CHECK (status IN ('queued', 'running', 'succeeded', 'failed')),
    -- Each claim counts an attempt; the count also fences out a runner
    -- whose lease ran out.
    attempts                  int         NOT NULL DEFAULT 0,
    lease_until               timestamptz,
    -- Set at the first claim and kept on retries, so a retry computes the
    -- same results.
    cutoff_at                 timestamptz,
    error_code                text,
    customers                 int,
    skipped                   int,
    current_total_minor       bigint,
    simulated_total_minor     bigint,
    created_at                timestamptz NOT NULL DEFAULT now(),
    started_at                timestamptz,
    finished_at               timestamptz
);

CREATE INDEX simulations_tenant_idx ON simulations (tenant_id, created_at DESC, id DESC);
CREATE INDEX simulations_due_idx ON simulations (created_at) WHERE status IN ('queued', 'running');

-- invoice_id has no foreign key on purpose: a key check locks the invoice
-- row, and the simulator must not touch invoice tables (FR-SIM-02).
CREATE TABLE simulation_results (
    tenant_id             uuid        NOT NULL REFERENCES tenants (id),
    simulation_id         uuid        NOT NULL REFERENCES simulations (id),
    customer_external_id  text        NOT NULL,
    basis                 text        NOT NULL CHECK (basis IN ('finalized', 'draft')),
    invoice_id            uuid,
    cutoff_at             timestamptz NOT NULL,
    current_total_minor   bigint      NOT NULL,
    simulated_total_minor bigint      NOT NULL,
    diff_minor            bigint      NOT NULL,
    PRIMARY KEY (simulation_id, customer_external_id)
);

-- Ingest outcomes per tenant and minute. API processes count in memory and
-- add their counts here every few seconds, so ingest transactions never
-- wait on these rows (ADR-0012).
CREATE TABLE ingest_stats (
    tenant_id uuid        NOT NULL REFERENCES tenants (id),
    minute    timestamptz NOT NULL,
    accepted  bigint      NOT NULL DEFAULT 0,
    duplicate bigint      NOT NULL DEFAULT 0,
    conflict  bigint      NOT NULL DEFAULT 0,
    invalid   bigint      NOT NULL DEFAULT 0,
    late      bigint      NOT NULL DEFAULT 0,
    PRIMARY KEY (tenant_id, minute)
);

-- Each INV-3 check at finalize, written outside the finalize transaction so
-- a refused finalize is still recorded. A log: no foreign key to invoices.
CREATE TABLE reconciliation_checks (
    id                   uuid        PRIMARY KEY,
    tenant_id            uuid        NOT NULL REFERENCES tenants (id),
    invoice_id           uuid        NOT NULL,
    customer_external_id text        NOT NULL,
    period_start         timestamptz NOT NULL,
    cutoff_at            timestamptz NOT NULL,
    outcome              text        NOT NULL CHECK (outcome IN ('ok', 'mismatch')),
    detail               text,
    checked_at           timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX reconciliation_checks_tenant_idx ON reconciliation_checks (tenant_id, checked_at DESC);
