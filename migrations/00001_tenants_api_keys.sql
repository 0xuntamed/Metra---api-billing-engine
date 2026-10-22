-- Phase 0: tenants and API keys (FR-AUTH-01..04).
-- Migrations are forward only (NFR-09): no Down section.

-- +goose Up
CREATE TABLE tenants (
    id         uuid        PRIMARY KEY,
    name       text        NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    -- ISO 4217, one currency per tenant in v1 (Q-2).
    currency   char(3)     NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE api_keys (
    id         uuid        PRIMARY KEY,
    tenant_id  uuid        NOT NULL REFERENCES tenants (id),
    name       text        NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    -- First characters of the plain key, for display only.
    key_prefix text        NOT NULL,
    -- SHA-256 of the plain key. The plain key is never stored (FR-AUTH-01).
    key_hash   bytea       NOT NULL UNIQUE CHECK (length(key_hash) = 32),
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz
);

CREATE INDEX api_keys_tenant_id_idx ON api_keys (tenant_id, created_at);
