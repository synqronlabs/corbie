-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Connected apps: apps registered by operators, the workspaces that installed
-- them, and the tokens issued to them (docs/concepts/identity/connected-applications.md). App access tokens are the OIDC library's encrypted format and are
-- stored by ID; refresh tokens are opaque and stored only as a hash.

-- +goose Up
CREATE TABLE app_clients (
    id uuid DEFAULT uuidv7() NOT NULL,
    client_id character varying(200) NOT NULL,
    display_name character varying(100) NOT NULL,
    homepage_url text DEFAULT ''::text NOT NULL,
    scopes text[] NOT NULL,
    status character varying(16) DEFAULT 'active'::character varying NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT app_clients_client_id_check CHECK (btrim(client_id) <> ''),
    CONSTRAINT app_clients_display_name_check CHECK (btrim(display_name) <> ''),
    CONSTRAINT app_clients_scopes_check CHECK (cardinality(scopes) > 0),
    CONSTRAINT app_clients_status_check CHECK (status::text = ANY (ARRAY['active'::character varying, 'suspended'::character varying]::text[]))
);
ALTER TABLE ONLY app_clients
    ADD CONSTRAINT app_clients_pkey PRIMARY KEY (id);
ALTER TABLE ONLY app_clients
    ADD CONSTRAINT app_clients_client_id_key UNIQUE (client_id);

-- A device authorization in progress: the device code and user code are stored
-- only as hashes, and granted_scopes is filled when the user approves.
CREATE TABLE app_device_authorizations (
    id uuid DEFAULT uuidv7() NOT NULL,
    app_client_id uuid NOT NULL,
    device_code_hash bytea NOT NULL,
    user_code_hash bytea NOT NULL,
    requested_scopes text[] NOT NULL,
    granted_scopes text[],
    status character varying(16) DEFAULT 'pending'::character varying NOT NULL,
    tenant_id uuid,
    approved_by uuid,
    approved_identity_id uuid,
    installation_id uuid,
    expires_at timestamp with time zone NOT NULL,
    approved_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT app_device_authorizations_status_check CHECK (status::text = ANY (ARRAY['pending'::character varying, 'approved'::character varying, 'denied'::character varying, 'consumed'::character varying]::text[])),
    CONSTRAINT app_device_authorizations_expiry_check CHECK (expires_at > created_at)
);
ALTER TABLE ONLY app_device_authorizations
    ADD CONSTRAINT app_device_authorizations_pkey PRIMARY KEY (id);
ALTER TABLE ONLY app_device_authorizations
    ADD CONSTRAINT app_device_authorizations_device_code_hash_key UNIQUE (device_code_hash);
ALTER TABLE ONLY app_device_authorizations
    ADD CONSTRAINT app_device_authorizations_user_code_hash_key UNIQUE (user_code_hash);
ALTER TABLE ONLY app_device_authorizations
    ADD CONSTRAINT app_device_authorizations_app_client_id_fkey FOREIGN KEY (app_client_id) REFERENCES app_clients(id) ON DELETE CASCADE;
ALTER TABLE ONLY app_device_authorizations
    ADD CONSTRAINT app_device_authorizations_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;
ALTER TABLE ONLY app_device_authorizations
    ADD CONSTRAINT app_device_authorizations_approved_by_fkey FOREIGN KEY (approved_by) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE ONLY app_device_authorizations
    ADD CONSTRAINT app_device_authorizations_approved_identity_id_fkey FOREIGN KEY (approved_identity_id) REFERENCES user_identities(id) ON DELETE SET NULL;
CREATE INDEX app_device_authorizations_expiry ON app_device_authorizations (expires_at);

-- An installation is one app approved in one workspace by one user.
CREATE TABLE app_installations (
    id uuid DEFAULT uuidv7() NOT NULL,
    app_client_id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    granted_scopes text[] NOT NULL,
    status character varying(16) DEFAULT 'active'::character varying NOT NULL,
    approved_by uuid NOT NULL,
    approved_identity_id uuid,
    approved_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    revoked_at timestamp with time zone,
    last_used_at timestamp with time zone,
    CONSTRAINT app_installations_scopes_check CHECK (cardinality(granted_scopes) > 0),
    CONSTRAINT app_installations_status_check CHECK (status::text = ANY (ARRAY['active'::character varying, 'revoked'::character varying]::text[]))
);
ALTER TABLE ONLY app_installations
    ADD CONSTRAINT app_installations_pkey PRIMARY KEY (id);
ALTER TABLE ONLY app_installations
    ADD CONSTRAINT app_installations_app_client_id_fkey FOREIGN KEY (app_client_id) REFERENCES app_clients(id) ON DELETE CASCADE;
ALTER TABLE ONLY app_installations
    ADD CONSTRAINT app_installations_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;
ALTER TABLE ONLY app_installations
    ADD CONSTRAINT app_installations_approved_by_fkey FOREIGN KEY (approved_by) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE ONLY app_installations
    ADD CONSTRAINT app_installations_approved_identity_id_fkey FOREIGN KEY (approved_identity_id) REFERENCES user_identities(id) ON DELETE SET NULL;
-- One live installation per app and workspace; a revoked one stays as history
-- and does not block a later approval.
CREATE UNIQUE INDEX app_installations_live ON app_installations (app_client_id, tenant_id) WHERE status <> 'revoked';
CREATE INDEX app_installations_tenant ON app_installations (tenant_id, approved_at DESC);
ALTER TABLE ONLY app_device_authorizations
    ADD CONSTRAINT app_device_authorizations_installation_id_fkey FOREIGN KEY (installation_id) REFERENCES app_installations(id) ON DELETE CASCADE;

-- One row per issued token pair: the access token's row (looked up by its ID)
-- and the refresh token's hash. Rotation fills refresh_revoked_at and replaced_by on the
-- old row; reuse of a rotated refresh token revokes the installation.
CREATE TABLE app_tokens (
    id uuid DEFAULT uuidv7() NOT NULL,
    installation_id uuid NOT NULL,
    refresh_token_hash bytea NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    refresh_expires_at timestamp with time zone NOT NULL,
    refresh_revoked_at timestamp with time zone,
    replaced_by uuid,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    last_used_at timestamp with time zone,
    CONSTRAINT app_tokens_expiry_check CHECK (expires_at > created_at),
    CONSTRAINT app_tokens_refresh_expiry_check CHECK (refresh_expires_at > created_at)
);
ALTER TABLE ONLY app_tokens
    ADD CONSTRAINT app_tokens_pkey PRIMARY KEY (id);
ALTER TABLE ONLY app_tokens
    ADD CONSTRAINT app_tokens_refresh_token_hash_key UNIQUE (refresh_token_hash);
ALTER TABLE ONLY app_tokens
    ADD CONSTRAINT app_tokens_installation_id_fkey FOREIGN KEY (installation_id) REFERENCES app_installations(id) ON DELETE CASCADE;
ALTER TABLE ONLY app_tokens
    ADD CONSTRAINT app_tokens_replaced_by_fkey FOREIGN KEY (replaced_by) REFERENCES app_tokens(id) ON DELETE SET NULL;
CREATE INDEX app_tokens_installation ON app_tokens (installation_id);

-- +goose Down
DROP TABLE app_tokens;
DROP TABLE app_installations;
DROP TABLE app_device_authorizations;
DROP TABLE app_clients;
