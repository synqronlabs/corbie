-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- A listener's client notifications can also be delivered to one of its workspace's webhook
-- endpoints. The reference is a column, not a dependency row, because it belongs to the listener's
-- notification setting rather than to a routing script.
--
-- The foreign key includes tenant_id, so a listener can only name an endpoint of its own
-- workspace, whatever the caller checked. It is NO ACTION rather than RESTRICT so deleting a
-- workspace, which cascades to both tables, is not refused. An endpoint a listener names cannot be
-- deleted (the foreign key) or deactivated (protect_notification_webhook_endpoint), and a listener
-- can only be pointed at an active endpoint (validate_listener_notification_webhook). The two
-- triggers serialize on the endpoint row, so a deactivation and a new reference cannot both win.
--
-- The column is nullable and new, so the previous image, whose queries name their columns, is
-- unaffected during a rolling deployment.

-- +goose Up
ALTER TABLE webhook_endpoints
    ADD CONSTRAINT webhook_endpoints_tenant_id_id_key UNIQUE (tenant_id, id);

ALTER TABLE listeners
    ADD COLUMN notification_webhook_id uuid,
    ADD CONSTRAINT listeners_notification_webhook_fkey
        FOREIGN KEY (tenant_id, notification_webhook_id) REFERENCES webhook_endpoints (tenant_id, id);

CREATE INDEX idx_listeners_notification_webhook
    ON listeners (tenant_id, notification_webhook_id)
    WHERE notification_webhook_id IS NOT NULL;

-- +goose StatementBegin
CREATE FUNCTION validate_listener_notification_webhook() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    PERFORM 1
    FROM webhook_endpoints
    WHERE tenant_id = NEW.tenant_id AND id = NEW.notification_webhook_id AND is_active
    FOR SHARE;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'listener notification webhook endpoint is unavailable'
            USING ERRCODE = '23503', CONSTRAINT = 'listener_notification_webhook_unavailable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION protect_notification_webhook_endpoint() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM listeners
        WHERE tenant_id = OLD.tenant_id AND notification_webhook_id = OLD.id
    ) THEN
        RAISE EXCEPTION 'webhook endpoint delivers a listener''s notifications'
            USING ERRCODE = '23503', CONSTRAINT = 'tenant_resource_referenced';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER listeners_validate_notification_webhook
    BEFORE INSERT OR UPDATE OF notification_webhook_id ON listeners
    FOR EACH ROW WHEN (NEW.notification_webhook_id IS NOT NULL)
    EXECUTE FUNCTION validate_listener_notification_webhook();

CREATE TRIGGER webhook_endpoints_protect_notification_references
    BEFORE UPDATE OF is_active ON webhook_endpoints
    FOR EACH ROW WHEN (OLD.is_active AND NOT NEW.is_active)
    EXECUTE FUNCTION protect_notification_webhook_endpoint();

-- +goose Down
DROP TRIGGER webhook_endpoints_protect_notification_references ON webhook_endpoints;
DROP TRIGGER listeners_validate_notification_webhook ON listeners;
DROP FUNCTION protect_notification_webhook_endpoint();
DROP FUNCTION validate_listener_notification_webhook();
DROP INDEX idx_listeners_notification_webhook;
ALTER TABLE listeners
    DROP CONSTRAINT listeners_notification_webhook_fkey,
    DROP COLUMN notification_webhook_id;
ALTER TABLE webhook_endpoints
    DROP CONSTRAINT webhook_endpoints_tenant_id_id_key;
