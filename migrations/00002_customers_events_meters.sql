-- Phase 1: customers, events, and meters (FR-ING-*, FR-MTR-*).
-- Migrations are forward only (NFR-09): no Down section.

-- +goose Up
CREATE TABLE customers (
    id          uuid        PRIMARY KEY,
    tenant_id   uuid        NOT NULL REFERENCES tenants (id),
    -- The tenant's own ID for the customer. Events refer to it (FR-ING-02).
    external_id text        NOT NULL CHECK (length(external_id) BETWEEN 1 AND 255),
    name        text        NOT NULL DEFAULT '' CHECK (length(name) <= 200),
    created_at  timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, external_id)
);

-- Dedup keys (FR-ING-03). Unpartitioned, because a unique index on the
-- partitioned events table would have to include occurred_at (FR-ING-10).
CREATE TABLE event_keys (
    tenant_id    uuid        NOT NULL REFERENCES tenants (id),
    event_id     text        NOT NULL,
    event_uuid   uuid        NOT NULL,
    occurred_at  timestamptz NOT NULL,
    payload_hash bytea       NOT NULL CHECK (length(payload_hash) = 32),
    PRIMARY KEY (tenant_id, event_id)
);

-- The event log: append-only, partitioned by month of occurred_at
-- (FR-ING-07, FR-ING-10). Monthly partitions are created by the partition
-- job (internal/ingest/partitions.go), not by migrations.
CREATE TABLE events (
    id                   uuid        NOT NULL,
    tenant_id            uuid        NOT NULL,
    event_id             text        NOT NULL,
    customer_external_id text        NOT NULL,
    event_type           text        NOT NULL,
    occurred_at          timestamptz NOT NULL,
    -- Set by the database, never by the client (FR-ING-06).
    ingested_at          timestamptz NOT NULL DEFAULT now(),
    properties           jsonb       NOT NULL,
    payload_hash         bytea       NOT NULL,
    PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);

-- Catches events outside every monthly partition. Rows here raise an alert,
-- because they block creating the matching partition (FR-ING-11).
CREATE TABLE events_default PARTITION OF events DEFAULT;

-- Serves both event listing and meter aggregation (ADR-0004).
CREATE INDEX events_customer_time_idx ON events (tenant_id, customer_external_id, occurred_at);

CREATE TABLE meters (
    id             uuid        PRIMARY KEY,
    tenant_id      uuid        NOT NULL REFERENCES tenants (id),
    key            text        NOT NULL CHECK (key ~ '^[a-z0-9][a-z0-9_.-]{0,63}$'),
    event_type     text        NOT NULL CHECK (length(event_type) BETWEEN 1 AND 255),
    aggregation    text        NOT NULL CHECK (aggregation IN ('count', 'sum', 'max', 'unique_count')),
    value_property text,
    -- {"property": [allowed values]}: equality or "in" checks (FR-MTR-03).
    filters        jsonb       NOT NULL DEFAULT '{}',
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, key),
    CHECK ((aggregation = 'count') = (value_property IS NULL))
);

-- +goose StatementBegin
CREATE FUNCTION forbid_change() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only: % is not allowed', TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

-- Events and dedup keys are append-only (FR-ING-07). Meters never change
-- once created; a change is a new meter (FR-MTR-04).
CREATE TRIGGER events_append_only BEFORE UPDATE OR DELETE ON events
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER events_no_truncate BEFORE TRUNCATE ON events
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
CREATE TRIGGER event_keys_append_only BEFORE UPDATE OR DELETE ON event_keys
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER event_keys_no_truncate BEFORE TRUNCATE ON event_keys
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
CREATE TRIGGER meters_immutable BEFORE UPDATE OR DELETE ON meters
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER meters_no_truncate BEFORE TRUNCATE ON meters
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
