-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- A published routing script's declared recipient sets are protected like its other declared
-- resources (issue #94): a set cannot be deleted while a published script declares it, and a
-- script cannot be published naming a set the workspace does not have. Emptying a declared set
-- stays allowed: an empty set is a deliberate state, and the script sees no members.
--
-- Only new dependency rows are validated, so a script published before this migration that names a
-- deleted set keeps running. Publishing it again, or rolling back to it, is refused until the set
-- exists. protect_referenced_tenant_resource now reads NEW.is_active only on an update, so a
-- table without that column can use it. The previous image deletes sets with the same statement
-- and maps the refusal to a 500, which a rolling deployment tolerates.

-- +goose Up
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION protect_referenced_tenant_resource() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    dependency_kind TEXT := TG_ARGV[0];
    reference_key TEXT := TG_ARGV[1];
BEGIN
    -- Nested so a DELETE never reads NEW.is_active: recipient_sets has no such column.
    IF TG_OP = 'UPDATE' THEN
        IF NEW.is_active THEN
            RETURN NEW;
        END IF;
    END IF;
    IF EXISTS (
        SELECT 1 FROM listener_script_dependencies
        WHERE tenant_id = OLD.tenant_id AND kind = dependency_kind AND ref = to_jsonb(OLD)->>reference_key
    ) THEN
        RAISE EXCEPTION 'tenant resource is referenced by a published routing script'
            USING ERRCODE = '23503', CONSTRAINT = 'tenant_resource_referenced';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION validate_listener_script_dependency() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    usable BOOLEAN;
    lease_pool_id UUID;
BEGIN
    CASE NEW.kind
        WHEN 'forward' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'smtp_forward_destination', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM smtp_forward_destinations
                WHERE tenant_id = NEW.tenant_id AND destination_ref = NEW.ref AND verification_status = 'verified'
            ) INTO usable;
        WHEN 'relay' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'smtp_relay', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM smtp_relays WHERE tenant_id = NEW.tenant_id AND relay_ref = NEW.ref AND is_active
            ) INTO usable;
        WHEN 'storage' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'storage_integration', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM storage_integrations WHERE tenant_id = NEW.tenant_id AND storage_ref = NEW.ref AND is_active
            ) INTO usable;
        WHEN 'endpoint' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'webhook_endpoint', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM webhook_endpoints WHERE tenant_id = NEW.tenant_id AND webhook_ref = NEW.ref AND is_active
            ) INTO usable;
        WHEN 'template' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'auto_reply_template', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM auto_reply_templates WHERE tenant_id = NEW.tenant_id AND template_ref = NEW.ref AND is_active
            ) INTO usable;
        WHEN 'pool' THEN
            SELECT lease.pool_id INTO lease_pool_id
            FROM dedicated_ip_leases AS lease
            WHERE lease.tenant_id = NEW.tenant_id AND lease.ref = NEW.ref;
            IF lease_pool_id IS NOT NULL THEN
                PERFORM lock_route_pool_reference(lease_pool_id);
            END IF;
            SELECT EXISTS (
                SELECT 1
                FROM ip_pools AS pool
                WHERE pool.id = lease_pool_id AND pool.status = 'active'
            ) INTO usable;
        WHEN 'sets' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'recipient_set', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM recipient_sets WHERE tenant_id = NEW.tenant_id AND set_ref = NEW.ref
            ) INTO usable;
    END CASE;
    IF NOT usable THEN
        RAISE EXCEPTION 'script dependency % % is unavailable', NEW.kind, NEW.ref
            USING ERRCODE = '23503', CONSTRAINT = 'listener_script_dependency_unavailable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

CREATE TRIGGER recipient_sets_lock_references BEFORE DELETE ON recipient_sets
    FOR EACH ROW EXECUTE FUNCTION lock_mutated_tenant_resource_reference('recipient_set', 'set_ref');
CREATE TRIGGER recipient_sets_protect_references BEFORE DELETE ON recipient_sets
    FOR EACH ROW EXECUTE FUNCTION protect_referenced_tenant_resource('sets', 'set_ref');

-- +goose Down
DROP TRIGGER recipient_sets_protect_references ON recipient_sets;
DROP TRIGGER recipient_sets_lock_references ON recipient_sets;

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION protect_referenced_tenant_resource() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    dependency_kind TEXT := TG_ARGV[0];
    reference_key TEXT := TG_ARGV[1];
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.is_active THEN
        RETURN NEW;
    END IF;
    IF EXISTS (
        SELECT 1 FROM listener_script_dependencies
        WHERE tenant_id = OLD.tenant_id AND kind = dependency_kind AND ref = to_jsonb(OLD)->>reference_key
    ) THEN
        RAISE EXCEPTION 'tenant resource is referenced by a published routing script'
            USING ERRCODE = '23503', CONSTRAINT = 'tenant_resource_referenced';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION validate_listener_script_dependency() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    usable BOOLEAN;
    lease_pool_id UUID;
BEGIN
    CASE NEW.kind
        WHEN 'forward' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'smtp_forward_destination', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM smtp_forward_destinations
                WHERE tenant_id = NEW.tenant_id AND destination_ref = NEW.ref AND verification_status = 'verified'
            ) INTO usable;
        WHEN 'relay' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'smtp_relay', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM smtp_relays WHERE tenant_id = NEW.tenant_id AND relay_ref = NEW.ref AND is_active
            ) INTO usable;
        WHEN 'storage' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'storage_integration', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM storage_integrations WHERE tenant_id = NEW.tenant_id AND storage_ref = NEW.ref AND is_active
            ) INTO usable;
        WHEN 'endpoint' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'webhook_endpoint', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM webhook_endpoints WHERE tenant_id = NEW.tenant_id AND webhook_ref = NEW.ref AND is_active
            ) INTO usable;
        WHEN 'template' THEN
            PERFORM lock_tenant_resource_reference(NEW.tenant_id, 'auto_reply_template', NEW.ref);
            SELECT EXISTS (
                SELECT 1 FROM auto_reply_templates WHERE tenant_id = NEW.tenant_id AND template_ref = NEW.ref AND is_active
            ) INTO usable;
        WHEN 'pool' THEN
            SELECT lease.pool_id INTO lease_pool_id
            FROM dedicated_ip_leases AS lease
            WHERE lease.tenant_id = NEW.tenant_id AND lease.ref = NEW.ref;
            IF lease_pool_id IS NOT NULL THEN
                PERFORM lock_route_pool_reference(lease_pool_id);
            END IF;
            SELECT EXISTS (
                SELECT 1
                FROM ip_pools AS pool
                WHERE pool.id = lease_pool_id AND pool.status = 'active'
            ) INTO usable;
        WHEN 'sets' THEN
            -- Recipient sets are read from a snapshot; a missing set has no
            -- members rather than breaking routing, so no guard applies.
            usable := TRUE;
    END CASE;
    IF NOT usable THEN
        RAISE EXCEPTION 'script dependency % % is unavailable', NEW.kind, NEW.ref
            USING ERRCODE = '23503', CONSTRAINT = 'listener_script_dependency_unavailable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
