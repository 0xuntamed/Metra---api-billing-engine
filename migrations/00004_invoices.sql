-- Phase 3: invoices, lines, voids, and the one-live-invoice claim
-- (FR-INV-*, INV-2, ADR-0007). Forward only (NFR-09).

-- +goose Up
CREATE TABLE invoices (
    id           uuid        PRIMARY KEY,
    tenant_id    uuid        NOT NULL REFERENCES tenants (id),
    customer_id  uuid        NOT NULL REFERENCES customers (id),
    period_start timestamptz NOT NULL,
    period_end   timestamptz NOT NULL CHECK (period_end > period_start),
    -- "void" is not a status: an invoice is voided when it has an
    -- invoice_voids row (FR-INV-05).
    status       text        NOT NULL CHECK (status IN ('draft', 'finalized')),
    currency     char(3)     NOT NULL,
    -- Only events with ingested_at <= cutoff_at are in the invoice (TL-4).
    cutoff_at    timestamptz NOT NULL,
    total_minor  bigint      NOT NULL,
    -- SHA-256 of `canonical`, the exact bytes of the canonical JSON (7.6.1).
    content_hash text        NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$'),
    canonical    text        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    updated_at   timestamptz NOT NULL DEFAULT now(),
    finalized_at timestamptz,
    CHECK ((status = 'finalized') = (finalized_at IS NOT NULL))
);

-- One draft per customer and period; a refresh rewrites it in place.
CREATE UNIQUE INDEX invoices_one_draft ON invoices (tenant_id, customer_id, period_start)
    WHERE status = 'draft';
CREATE INDEX invoices_customer_period_idx ON invoices (tenant_id, customer_id, period_start);

CREATE TABLE invoice_lines (
    id              uuid        PRIMARY KEY,
    tenant_id       uuid        NOT NULL REFERENCES tenants (id),
    invoice_id      uuid        NOT NULL REFERENCES invoices (id),
    -- Lines are stored in canonical order (CJ-4).
    position        int         NOT NULL CHECK (position >= 0),
    kind            text        NOT NULL CHECK (kind IN ('usage', 'flat', 'minimum', 'adjustment', 'credit')),
    description     text        NOT NULL,
    part_start      timestamptz NOT NULL,
    part_end        timestamptz NOT NULL,
    plan_version_id uuid        NOT NULL REFERENCES plan_versions (id),
    component_id    uuid        REFERENCES price_components (id),
    meter_key       text,
    quantity        numeric     NOT NULL,
    -- Adjustment lines only (TL-3a, Phase 4).
    prior_quantity  numeric,
    amount_minor    bigint      NOT NULL,
    -- The frozen query behind a usage line (FR-INV-07).
    lineage         jsonb,
    -- The rating steps, for explain (FR-EXP-01). Not part of the hash (CJ-1).
    steps           jsonb       NOT NULL,
    UNIQUE (invoice_id, position)
);

CREATE TABLE invoice_voids (
    invoice_id   uuid        PRIMARY KEY REFERENCES invoices (id),
    tenant_id    uuid        NOT NULL REFERENCES tenants (id),
    voided_at    timestamptz NOT NULL,
    reason       text        NOT NULL CHECK (length(reason) BETWEEN 1 AND 500),
    -- SHA-256 of the canonical reversing record.
    content_hash text        NOT NULL CHECK (content_hash ~ '^[0-9a-f]{64}$')
);

-- At most one finalized, non-voided invoice per customer and period
-- (FR-INV-11). Finalize inserts the claim; void removes it.
CREATE TABLE live_invoices (
    tenant_id    uuid        NOT NULL REFERENCES tenants (id),
    customer_id  uuid        NOT NULL REFERENCES customers (id),
    period_start timestamptz NOT NULL,
    invoice_id   uuid        NOT NULL UNIQUE REFERENCES invoices (id),
    PRIMARY KEY (tenant_id, customer_id, period_start)
);

-- A finalized invoice never changes (FR-INV-04, INV-2). Drafts may be
-- rewritten, and a draft may become finalized.
-- +goose StatementBegin
CREATE FUNCTION invoice_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.status = 'finalized' THEN
        RAISE EXCEPTION 'invoice % is finalized: % is not allowed', OLD.id, TG_OP
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION invoice_line_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    inv uuid := CASE WHEN TG_OP = 'DELETE' THEN OLD.invoice_id ELSE NEW.invoice_id END;
BEGIN
    IF (SELECT status FROM invoices WHERE id = inv) = 'finalized'
       OR (TG_OP = 'UPDATE' AND (SELECT status FROM invoices WHERE id = OLD.invoice_id) = 'finalized') THEN
        RAISE EXCEPTION 'invoice % is finalized: % on its lines is not allowed', inv, TG_OP
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- The claim on a period goes away only when its invoice is voided.
-- +goose StatementBegin
CREATE FUNCTION live_invoice_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' AND EXISTS (SELECT 1 FROM invoice_voids WHERE invoice_id = OLD.invoice_id) THEN
        RETURN OLD;
    END IF;
    RAISE EXCEPTION 'live_invoices: % is allowed only for a voided invoice', TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER invoices_guard BEFORE UPDATE OR DELETE ON invoices
    FOR EACH ROW EXECUTE FUNCTION invoice_guard();
CREATE TRIGGER invoices_no_truncate BEFORE TRUNCATE ON invoices
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
CREATE TRIGGER invoice_lines_guard BEFORE INSERT OR UPDATE OR DELETE ON invoice_lines
    FOR EACH ROW EXECUTE FUNCTION invoice_line_guard();
CREATE TRIGGER invoice_lines_no_truncate BEFORE TRUNCATE ON invoice_lines
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
CREATE TRIGGER invoice_voids_immutable BEFORE UPDATE OR DELETE ON invoice_voids
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER invoice_voids_no_truncate BEFORE TRUNCATE ON invoice_voids
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
CREATE TRIGGER live_invoices_guard BEFORE UPDATE OR DELETE ON live_invoices
    FOR EACH ROW EXECUTE FUNCTION live_invoice_guard();
