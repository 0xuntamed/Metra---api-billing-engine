-- Phase 2: plans, versions, price components, and subscriptions (FR-PLN-*).
-- Migrations are forward only (NFR-09): no Down section.

-- +goose Up
-- btree_gist lets the subscription exclusion constraint mix = and && .
CREATE EXTENSION IF NOT EXISTS btree_gist;

CREATE TABLE plans (
    id         uuid        PRIMARY KEY,
    tenant_id  uuid        NOT NULL REFERENCES tenants (id),
    key        text        NOT NULL CHECK (key ~ '^[a-z0-9][a-z0-9_.-]{0,63}$'),
    name       text        NOT NULL CHECK (length(name) BETWEEN 1 AND 200),
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, key)
);

CREATE TABLE plan_versions (
    id             uuid        PRIMARY KEY,
    tenant_id      uuid        NOT NULL REFERENCES tenants (id),
    plan_id        uuid        NOT NULL REFERENCES plans (id),
    version        int         NOT NULL CHECK (version > 0),
    status         text        NOT NULL DEFAULT 'draft' CHECK (status IN ('draft', 'published')),
    -- Decimal string in major units (MR-2). NULL means no commit.
    minimum_commit text,
    created_at     timestamptz NOT NULL DEFAULT now(),
    published_at   timestamptz,
    UNIQUE (plan_id, version),
    CHECK ((status = 'published') = (published_at IS NOT NULL))
);

CREATE TABLE price_components (
    id              uuid  PRIMARY KEY,
    tenant_id       uuid  NOT NULL REFERENCES tenants (id),
    plan_version_id uuid  NOT NULL REFERENCES plan_versions (id),
    position        int   NOT NULL CHECK (position >= 0),
    name            text  NOT NULL,
    meter_id        uuid  REFERENCES meters (id),
    model           text  NOT NULL CHECK (model IN ('flat', 'per_unit', 'graduated', 'volume')),
    -- Prices as decimal strings: {"amount"} | {"unit_price","included"} |
    -- {"tiers":[{"up_to","unit_price"}],"included"}. Validated by rating.
    config          jsonb NOT NULL,
    UNIQUE (plan_version_id, position),
    CHECK ((model = 'flat') = (meter_id IS NULL))
);

CREATE TABLE subscriptions (
    id              uuid        PRIMARY KEY,
    tenant_id       uuid        NOT NULL REFERENCES tenants (id),
    customer_id     uuid        NOT NULL REFERENCES customers (id),
    plan_version_id uuid        NOT NULL REFERENCES plan_versions (id),
    starts_at       timestamptz NOT NULL,
    -- NULL means open-ended.
    ends_at         timestamptz,
    created_at      timestamptz NOT NULL DEFAULT now(),
    CHECK (ends_at IS NULL OR ends_at > starts_at),
    -- At most one subscription per customer at any instant (FR-PLN-06),
    -- enforced by the database even under concurrent requests.
    CONSTRAINT subscriptions_no_overlap EXCLUDE USING gist (
        tenant_id WITH =, customer_id WITH =, tstzrange(starts_at, ends_at) WITH &&)
);

-- A published version never changes (FR-PLN-01). The only change a version
-- row ever gets is draft -> published.
-- +goose StatementBegin
CREATE FUNCTION plan_version_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.status = 'draft' AND NEW.status = 'published'
       AND (NEW.id, NEW.tenant_id, NEW.plan_id, NEW.version, NEW.minimum_commit, NEW.created_at)
           IS NOT DISTINCT FROM
           (OLD.id, OLD.tenant_id, OLD.plan_id, OLD.version, OLD.minimum_commit, OLD.created_at) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'plan_versions: only draft -> published is allowed (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

-- Components belong to their version for good: none can be added to a
-- published version.
-- +goose StatementBegin
CREATE FUNCTION price_component_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF (SELECT status FROM plan_versions WHERE id = NEW.plan_version_id) <> 'draft' THEN
        RAISE EXCEPTION 'price_components: plan version % is published', NEW.plan_version_id
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- A subscription's only change is setting its end, once.
-- +goose StatementBegin
CREATE FUNCTION subscription_guard() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'UPDATE'
       AND OLD.ends_at IS NULL AND NEW.ends_at IS NOT NULL
       AND (NEW.id, NEW.tenant_id, NEW.customer_id, NEW.plan_version_id, NEW.starts_at, NEW.created_at)
           IS NOT DISTINCT FROM
           (OLD.id, OLD.tenant_id, OLD.customer_id, OLD.plan_version_id, OLD.starts_at, OLD.created_at) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'subscriptions: only setting ends_at once is allowed (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER plans_immutable BEFORE UPDATE OR DELETE ON plans
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER plan_versions_guard BEFORE UPDATE OR DELETE ON plan_versions
    FOR EACH ROW EXECUTE FUNCTION plan_version_guard();
CREATE TRIGGER plan_versions_no_truncate BEFORE TRUNCATE ON plan_versions
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
CREATE TRIGGER price_components_insert_guard BEFORE INSERT ON price_components
    FOR EACH ROW EXECUTE FUNCTION price_component_guard();
CREATE TRIGGER price_components_immutable BEFORE UPDATE OR DELETE ON price_components
    FOR EACH ROW EXECUTE FUNCTION forbid_change();
CREATE TRIGGER price_components_no_truncate BEFORE TRUNCATE ON price_components
    FOR EACH STATEMENT EXECUTE FUNCTION forbid_change();
CREATE TRIGGER subscriptions_guard BEFORE UPDATE OR DELETE ON subscriptions
    FOR EACH ROW EXECUTE FUNCTION subscription_guard();
