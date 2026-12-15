-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- A webhook subscription delivers a listener's client notification events to one of its
-- workspace's webhook endpoints. A listener has any number of subscriptions, so tools that
-- register webhooks for themselves (a test and a production registration, say) do not overwrite
-- each other.
--
-- Both foreign keys include tenant_id, so a subscription can only join a listener and an endpoint
-- of its own workspace, whatever the caller checked. Deleting a listener removes its
-- subscriptions. The endpoint key is NO ACTION rather than RESTRICT so deleting a workspace,
-- which cascades to all three tables, is not refused; an endpoint a subscription names cannot be
-- deleted (the foreign key) or deactivated (protect_subscribed_webhook_endpoint), and a
-- subscription can only name an active endpoint (validate_webhook_subscription_endpoint). The two
-- triggers serialize on the endpoint row, so a deactivation and a new subscription cannot both
-- win.
--
-- event_types is a non-empty set of accepted, attempt, and fault, or exactly {*} for every type,
-- including types added later. The control plane removes duplicates and sorts the set.
--
-- max_webhook_subscriptions_per_listener bounds each listener's subscriptions; existing profiles
-- get the default of 10.

-- +goose Up
ALTER TABLE webhook_endpoints
    ADD CONSTRAINT webhook_endpoints_tenant_id_id_key UNIQUE (tenant_id, id);

CREATE TABLE webhook_subscriptions (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid NOT NULL,
    webhook_endpoint_id uuid NOT NULL,
    event_types text[] NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT webhook_subscriptions_pkey PRIMARY KEY (id),
    CONSTRAINT webhook_subscriptions_listener_endpoint_key UNIQUE (listener_id, webhook_endpoint_id),
    CONSTRAINT webhook_subscriptions_tenant_id_fkey
        FOREIGN KEY (tenant_id) REFERENCES tenants (id) ON DELETE CASCADE,
    CONSTRAINT webhook_subscriptions_listener_fkey
        FOREIGN KEY (tenant_id, listener_id) REFERENCES listeners (tenant_id, id) ON DELETE CASCADE,
    CONSTRAINT webhook_subscriptions_endpoint_fkey
        FOREIGN KEY (tenant_id, webhook_endpoint_id) REFERENCES webhook_endpoints (tenant_id, id),
    CONSTRAINT webhook_subscriptions_event_types_check CHECK (
        event_types = ARRAY['*']::text[]
        OR (cardinality(event_types) > 0 AND event_types <@ ARRAY['accepted', 'attempt', 'fault']::text[])
    )
);

CREATE INDEX idx_webhook_subscriptions_tenant_listener
    ON webhook_subscriptions (tenant_id, listener_id);
CREATE INDEX idx_webhook_subscriptions_tenant_endpoint
    ON webhook_subscriptions (tenant_id, webhook_endpoint_id);

-- +goose StatementBegin
CREATE FUNCTION validate_webhook_subscription_endpoint() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    PERFORM 1
    FROM webhook_endpoints
    WHERE tenant_id = NEW.tenant_id AND id = NEW.webhook_endpoint_id AND is_active
    FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'webhook subscription endpoint is unavailable'
            USING ERRCODE = '23503', CONSTRAINT = 'webhook_subscription_endpoint_unavailable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION protect_subscribed_webhook_endpoint() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM webhook_subscriptions
        WHERE tenant_id = OLD.tenant_id AND webhook_endpoint_id = OLD.id
    ) THEN
        RAISE EXCEPTION 'webhook endpoint delivers a webhook subscription'
            USING ERRCODE = '23503', CONSTRAINT = 'tenant_resource_referenced';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER webhook_subscriptions_validate_endpoint
    BEFORE INSERT OR UPDATE OF webhook_endpoint_id ON webhook_subscriptions
    FOR EACH ROW
    EXECUTE FUNCTION validate_webhook_subscription_endpoint();

CREATE TRIGGER webhook_endpoints_protect_subscriptions
    BEFORE UPDATE OF is_active ON webhook_endpoints
    FOR EACH ROW WHEN (OLD.is_active AND NOT NEW.is_active)
    EXECUTE FUNCTION protect_subscribed_webhook_endpoint();

ALTER TABLE limit_profile_limits
    ADD COLUMN max_webhook_subscriptions_per_listener integer DEFAULT 10 NOT NULL,
    ADD CONSTRAINT limit_profile_limits_max_webhook_subscriptions_per_listener_check
        CHECK (max_webhook_subscriptions_per_listener >= -1);

ALTER TABLE tenant_limit_overrides
    ADD COLUMN max_webhook_subscriptions_per_listener integer,
    ADD CONSTRAINT tenant_limit_overrides_max_webhook_subscriptions_per_listener_check
        CHECK (max_webhook_subscriptions_per_listener >= -1);

-- +goose Down
ALTER TABLE tenant_limit_overrides
    DROP COLUMN max_webhook_subscriptions_per_listener;
ALTER TABLE limit_profile_limits
    DROP COLUMN max_webhook_subscriptions_per_listener;
DROP TRIGGER webhook_endpoints_protect_subscriptions ON webhook_endpoints;
DROP TRIGGER webhook_subscriptions_validate_endpoint ON webhook_subscriptions;
DROP FUNCTION protect_subscribed_webhook_endpoint();
DROP FUNCTION validate_webhook_subscription_endpoint();
DROP TABLE webhook_subscriptions;
ALTER TABLE webhook_endpoints
    DROP CONSTRAINT webhook_endpoints_tenant_id_id_key;
