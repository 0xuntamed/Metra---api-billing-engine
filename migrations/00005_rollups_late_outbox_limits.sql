-- Phase 4: rollups and the aggregator cursor, late periods and adjustment
-- lines, plan limits, the outbox and webhook deliveries (ADR-0008..0010).
-- Forward only (NFR-09).

-- +goose Up

-- The ingest transaction's ID, as a bigint. Transaction IDs below the
-- oldest one still running are all finished, which gives the aggregator a
-- safe point no in-flight ingest can fall behind (ADR-0008, R-1).
ALTER TABLE events ADD COLUMN ingest_xid bigint NOT NULL DEFAULT (pg_current_xact_id()::text::bigint);
CREATE INDEX events_tenant_xid_idx ON events (tenant_id, ingest_xid);

-- One cursor per meter (FR-AGG-02, ADR-0008): every event of the tenant
-- with ingest_xid <= through_xid is in that meter's rollups. A meter created
-- later starts at 0 and backfills. through_at is when it last caught up.
CREATE TABLE aggregator_cursors (
    tenant_id   uuid        NOT NULL REFERENCES tenants (id),
    meter_id    uuid        NOT NULL REFERENCES meters (id),
    through_xid bigint      NOT NULL DEFAULT 0,
    through_at  timestamptz NOT NULL DEFAULT '1970-01-01 00:00:00+00',
    updated_at  timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, meter_id)
);

-- Hourly rollups per meter and customer (FR-AGG-01). A cache: invoices
-- never read them (FR-AGG-04). count, sum, and max merge exactly; the
-- hourly unique count is recomputed for display only (FR-AGG-05).
CREATE TABLE meter_rollups (
    tenant_id            uuid        NOT NULL REFERENCES tenants (id),
    meter_id             uuid        NOT NULL REFERENCES meters (id),
    customer_external_id text        NOT NULL,
    hour                 timestamptz NOT NULL,
    -- Events the meter selects (type and filters).
    event_count          bigint      NOT NULL,
    -- Of those, events with a valid value for the meter.
    value_count          bigint      NOT NULL,
    sum_value            numeric,
    max_value            numeric,
    unique_count         bigint,
    PRIMARY KEY (tenant_id, meter_id, customer_external_id, hour)
);

-- Months that had ended when one of their events arrived, with the latest
-- such ingest time (section 9.3, ADR-0009). Drafts and finalizes look here
-- for adjustments.
CREATE TABLE late_periods (
    tenant_id            uuid        NOT NULL REFERENCES tenants (id),
    customer_external_id text        NOT NULL,
    period_start         timestamptz NOT NULL,
    late_events          bigint      NOT NULL,
    first_seen           timestamptz NOT NULL DEFAULT now(),
    last_seen            timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, customer_external_id, period_start)
);

-- The finalized invoice an adjustment line corrects (TL-2).
ALTER TABLE invoice_lines ADD COLUMN adjusts_invoice_id uuid REFERENCES invoices (id);
CREATE INDEX invoice_lines_adjusts_idx ON invoice_lines (tenant_id, adjusts_invoice_id)
    WHERE adjusts_invoice_id IS NOT NULL;

-- Soft and hard limits per meter, part of an immutable plan version
-- (FR-LIM-02). Usage is measured per calendar month.
CREATE TABLE plan_limits (
    plan_version_id uuid    NOT NULL REFERENCES plan_versions (id),
    tenant_id       uuid    NOT NULL REFERENCES tenants (id),
    meter_id        uuid    NOT NULL REFERENCES meters (id),
    soft_limit      numeric CHECK (soft_limit >= 0),
    hard_limit      numeric CHECK (hard_limit >= 0),
    PRIMARY KEY (plan_version_id, meter_id),
    CHECK (soft_limit IS NOT NULL OR hard_limit IS NOT NULL),
    CHECK (soft_limit IS NULL OR hard_limit IS NULL OR soft_limit <= hard_limit)
);

-- One threshold.reached per customer, meter, month, and level.
CREATE TABLE threshold_alerts (
    tenant_id            uuid        NOT NULL REFERENCES tenants (id),
    customer_external_id text        NOT NULL,
    meter_id             uuid        NOT NULL REFERENCES meters (id),
    period_start         timestamptz NOT NULL,
    level                text        NOT NULL CHECK (level IN ('soft', 'hard')),
    reached_at           timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, customer_external_id, meter_id, period_start, level)
);

CREATE TABLE webhook_endpoints (
    id          uuid        PRIMARY KEY,
    tenant_id   uuid        NOT NULL REFERENCES tenants (id),
    url         text        NOT NULL CHECK (length(url) BETWEEN 1 AND 2048),
    -- The HMAC signing secret (FR-WHK-04). Never logged (NFR-06).
    secret      text        NOT NULL,
    events      text[]      NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    disabled_at timestamptz
);
CREATE INDEX webhook_endpoints_tenant_idx ON webhook_endpoints (tenant_id);

-- The transactional outbox (FR-WHK-02): written in the same transaction as
-- the state change it reports. The id is the message ID receivers use to
-- deduplicate (FR-WHK-03); body is the exact bytes delivered and signed.
CREATE TABLE outbox_messages (
    id         uuid        PRIMARY KEY,
    tenant_id  uuid        NOT NULL REFERENCES tenants (id),
    event_type text        NOT NULL CHECK (event_type IN ('invoice.finalized', 'invoice.voided', 'threshold.reached')),
    body       text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE webhook_deliveries (
    message_id      uuid        NOT NULL REFERENCES outbox_messages (id),
    endpoint_id     uuid        NOT NULL REFERENCES webhook_endpoints (id),
    tenant_id       uuid        NOT NULL REFERENCES tenants (id),
    attempts        int         NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    delivered_at    timestamptz,
    failed_at       timestamptz,
    last_status     int,
    last_error      text,
    PRIMARY KEY (message_id, endpoint_id)
);
CREATE INDEX webhook_deliveries_due_idx ON webhook_deliveries (next_attempt_at)
    WHERE delivered_at IS NULL AND failed_at IS NULL;

CREATE TRIGGER plan_limits_insert_guard BEFORE INSERT ON plan_limits
    FOR EACH ROW EXECUTE FUNCTION price_component_guard();
CREATE TRIGGER plan_limits_immutable BEFORE UPDATE OR DELETE ON plan_limits
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER outbox_messages_append_only BEFORE UPDATE OR DELETE ON outbox_messages
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
