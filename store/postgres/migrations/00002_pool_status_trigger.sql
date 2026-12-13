-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- The baseline moved the pool status trigger from mxRaven's ip_pool_lifecycle, keyed by pool_id,
-- onto ip_pools, keyed by id, but protect_referenced_dedicated_ip_pool still read OLD.pool_id, so
-- no active pool could change status. Take the pool's id from the column the firing table has.

-- +goose Up
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION protect_referenced_dedicated_ip_pool() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    scoped_tenant UUID;
    target_pool UUID;
BEGIN
    IF TG_TABLE_NAME = 'ip_pools' THEN
        target_pool := OLD.id;
    ELSE
        target_pool := OLD.pool_id;
        scoped_tenant := OLD.tenant_id;
    END IF;
    PERFORM lock_route_pool_reference(target_pool);
    IF EXISTS (
        SELECT 1
        FROM listener_script_dependencies AS dependency
        JOIN dedicated_ip_leases AS lease
          ON lease.tenant_id = dependency.tenant_id AND lease.ref = dependency.ref
        WHERE dependency.kind = 'pool' AND lease.pool_id = target_pool
          AND (scoped_tenant IS NULL OR lease.tenant_id = scoped_tenant)
    ) THEN
        RAISE EXCEPTION 'dedicated IP pool is referenced by a published routing script'
            USING ERRCODE = '23503', CONSTRAINT = 'dedicated_ip_pool_referenced';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION protect_referenced_dedicated_ip_pool() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    scoped_tenant UUID;
BEGIN
    PERFORM lock_route_pool_reference(OLD.pool_id);
    IF TG_TABLE_NAME = 'dedicated_ip_leases' THEN
        scoped_tenant := OLD.tenant_id;
    END IF;
    IF EXISTS (
        SELECT 1
        FROM listener_script_dependencies AS dependency
        JOIN dedicated_ip_leases AS lease
          ON lease.tenant_id = dependency.tenant_id AND lease.ref = dependency.ref
        WHERE dependency.kind = 'pool' AND lease.pool_id = OLD.pool_id
          AND (scoped_tenant IS NULL OR lease.tenant_id = scoped_tenant)
    ) THEN
        RAISE EXCEPTION 'dedicated IP pool is referenced by a published routing script'
            USING ERRCODE = '23503', CONSTRAINT = 'dedicated_ip_pool_referenced';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd
