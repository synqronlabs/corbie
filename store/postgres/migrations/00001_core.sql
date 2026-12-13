-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- +goose Up

-- The core schema baseline. It replaces mxRaven's 96 migrations: the core tables as they stood at
-- mxraven@afc0cba1, with the changes listed in docs/porting/inventory.md ("Schema"), plus the
-- identity tables (docs/design/identity.md), tenant holds and feature settings
-- (core/ARCHITECTURE.md, extension points), and the IP inventory (core/docs/design/delivery.md).
-- Applied schema is never rewritten: a change is a new migration after this one.

CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- edge_agents: one row per machine that holds sending IPs (core/docs/design/delivery.md). An agent
-- is enrolled with a single-use token, stored only as its SHA-256 hash; its NATS credentials are a
-- secret reference. config_generation tells a connected agent to reconnect when its pools change.
CREATE TABLE edge_agents (
    id uuid DEFAULT uuidv7() NOT NULL,
    name character varying(100) NOT NULL,
    status character varying(32) DEFAULT 'enrolling'::character varying NOT NULL,
    enrollment_token_hash bytea,
    enrollment_expires_at timestamp with time zone,
    credential_ref text,
    version text,
    config_generation bigint DEFAULT 1 NOT NULL,
    last_seen_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT edge_agents_name_check CHECK (((name)::text ~ '^[a-z0-9][a-z0-9.-]*$'::text)),
    CONSTRAINT edge_agents_status_check CHECK (((status)::text = ANY ((ARRAY['enrolling'::character varying, 'active'::character varying, 'revoked'::character varying])::text[]))),
    CONSTRAINT edge_agents_enrollment_check CHECK (((((status)::text = 'enrolling'::text) = (enrollment_token_hash IS NOT NULL)) AND ((enrollment_token_hash IS NULL) = (enrollment_expires_at IS NULL)))),
    CONSTRAINT edge_agents_active_credential_check CHECK ((((status)::text <> 'active'::text) OR (credential_ref IS NOT NULL))),
    CONSTRAINT edge_agents_config_generation_check CHECK ((config_generation > 0))
);
ALTER TABLE ONLY edge_agents
    ADD CONSTRAINT edge_agents_pkey PRIMARY KEY (id);
ALTER TABLE ONLY edge_agents
    ADD CONSTRAINT edge_agents_name_key UNIQUE (name);
CREATE UNIQUE INDEX edge_agents_enrollment_token_hash ON edge_agents USING btree (enrollment_token_hash) WHERE (enrollment_token_hash IS NOT NULL);

-- warmup_schedules: a named list of (day, daily cap) steps, as a JSON array of
-- {"day": n, "daily_cap": n} objects in ascending day order. The edge agent spends an IP's cap as a
-- rate across the day.
CREATE TABLE warmup_schedules (
    id uuid DEFAULT uuidv7() NOT NULL,
    name character varying(100) NOT NULL,
    steps jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT warmup_schedules_steps_check CHECK (((jsonb_typeof(steps) = 'array'::text) AND (jsonb_array_length(steps) > 0)))
);
ALTER TABLE ONLY warmup_schedules
    ADD CONSTRAINT warmup_schedules_pkey PRIMARY KEY (id);
ALTER TABLE ONLY warmup_schedules
    ADD CONSTRAINT warmup_schedules_name_key UNIQUE (name);

-- tenants
CREATE TABLE tenants (
    id uuid DEFAULT uuidv7() NOT NULL,
    slug character varying(63) NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    status character varying(32) DEFAULT 'active'::character varying NOT NULL,
    closing_at timestamp with time zone,
    CONSTRAINT tenants_slug_check CHECK (((slug)::text ~ '^[a-z0-9][a-z0-9-]*[a-z0-9]$'::text)),
    CONSTRAINT tenants_status_check CHECK (((status)::text = ANY ((ARRAY['active'::character varying, 'closing'::character varying])::text[]))),
    CONSTRAINT tenants_closing_state_check CHECK ((((status)::text = 'closing'::text) = (closing_at IS NOT NULL)))
);
ALTER TABLE ONLY tenants
    ADD CONSTRAINT tenants_pkey PRIMARY KEY (id);
ALTER TABLE ONLY tenants
    ADD CONSTRAINT tenants_slug_key UNIQUE (slug);
CREATE INDEX idx_tenants_status ON tenants USING btree (status);

-- domains
CREATE TABLE domains (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    domain_name character varying(255) NOT NULL,
    verification_token character varying(100) NOT NULL,
    dkim_active_selector character varying(10) DEFAULT 's1'::character varying,
    spf_verified boolean DEFAULT false,
    dkim_verified boolean DEFAULT false,
    dmarc_verified boolean DEFAULT false,
    status character varying(50) DEFAULT 'pending'::character varying,
    dkim_active_verified boolean DEFAULT false NOT NULL,
    dkim_staging_verified boolean DEFAULT false NOT NULL,
    dns_last_checked_at timestamp with time zone,
    dmarc_report_address text,
    sending_enabled boolean DEFAULT true NOT NULL,
    CONSTRAINT domains_dkim_active_selector_check CHECK (((dkim_active_selector)::text = ANY ((ARRAY['s1'::character varying, 's2'::character varying])::text[]))),
    CONSTRAINT domains_status_check CHECK (((status)::text = ANY ((ARRAY['pending'::character varying, 'verified'::character varying, 'suspended'::character varying])::text[])))
);
ALTER TABLE ONLY domains
    ADD CONSTRAINT domains_pkey PRIMARY KEY (id);
ALTER TABLE ONLY domains
    ADD CONSTRAINT domains_tenant_id_id_unique UNIQUE (tenant_id, id);
ALTER TABLE ONLY domains
    ADD CONSTRAINT domains_verification_token_key UNIQUE (verification_token);
CREATE UNIQUE INDEX domains_domain_name_global_unique ON domains USING btree (lower((domain_name)::text));
CREATE INDEX idx_domains_resource_search_trgm ON domains USING gin (lower(((((((((id)::text || ' '::text) || (domain_name)::text) || ' '::text) || (domain_name)::text) || ' '::text) || 'Sending domain · '::text) || (COALESCE(status, ''::character varying))::text)) gin_trgm_ops);
CREATE INDEX idx_domains_search_trgm ON domains USING gin (lower((domain_name)::text) gin_trgm_ops);
ALTER TABLE ONLY domains
    ADD CONSTRAINT domains_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- recipient_sets
CREATE TABLE recipient_sets (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    set_ref character varying(100) NOT NULL,
    display_name character varying(255),
    description text,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT recipient_sets_set_ref_check CHECK (((set_ref)::text ~ '^[A-Za-z0-9][A-Za-z0-9._-]*$'::text))
);
ALTER TABLE ONLY recipient_sets
    ADD CONSTRAINT recipient_sets_pkey PRIMARY KEY (id);
ALTER TABLE ONLY recipient_sets
    ADD CONSTRAINT recipient_sets_tenant_id_set_ref_key UNIQUE (tenant_id, set_ref);
CREATE INDEX idx_recipient_sets_resource_search_trgm ON recipient_sets USING gin (lower((((((((id)::text || ' '::text) || (COALESCE(display_name, set_ref))::text) || ' '::text) || (set_ref)::text) || ' '::text) || COALESCE(description, 'Recipient set'::text))) gin_trgm_ops);
CREATE INDEX idx_recipient_sets_search_trgm ON recipient_sets USING gin (lower((((((set_ref)::text || ' '::text) || (COALESCE(display_name, ''::character varying))::text) || ' '::text) || COALESCE(description, ''::text))) gin_trgm_ops);
CREATE INDEX idx_recipient_sets_tenant ON recipient_sets USING btree (tenant_id, set_ref);
ALTER TABLE ONLY recipient_sets
    ADD CONSTRAINT recipient_sets_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- recipient_set_members
CREATE TABLE recipient_set_members (
    recipient_set_id uuid NOT NULL,
    email_address character varying(255) NOT NULL,
    added_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT recipient_set_members_email_address_check CHECK (((email_address)::text = lower((email_address)::text)))
);
ALTER TABLE ONLY recipient_set_members
    ADD CONSTRAINT recipient_set_members_pkey PRIMARY KEY (recipient_set_id, email_address);
CREATE INDEX idx_recipient_set_members_added_at ON recipient_set_members USING btree (recipient_set_id, added_at, email_address);
CREATE INDEX idx_recipient_set_members_email_trgm ON recipient_set_members USING gin (lower((email_address)::text) gin_trgm_ops);
CREATE INDEX idx_recipient_set_members_set ON recipient_set_members USING btree (recipient_set_id, email_address);
ALTER TABLE ONLY recipient_set_members
    ADD CONSTRAINT recipient_set_members_recipient_set_id_fkey FOREIGN KEY (recipient_set_id) REFERENCES recipient_sets(id) ON DELETE CASCADE;

-- auto_reply_templates
CREATE TABLE auto_reply_templates (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    template_ref character varying(100) NOT NULL,
    display_name character varying(255) NOT NULL,
    from_address character varying(320) NOT NULL,
    subject text NOT NULL,
    text_body text,
    html_body text,
    headers jsonb DEFAULT '[]'::jsonb NOT NULL,
    is_active boolean DEFAULT false,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT auto_reply_templates_check CHECK (((text_body IS NOT NULL) OR (html_body IS NOT NULL)))
);
ALTER TABLE ONLY auto_reply_templates
    ADD CONSTRAINT auto_reply_templates_pkey PRIMARY KEY (id);
ALTER TABLE ONLY auto_reply_templates
    ADD CONSTRAINT auto_reply_templates_tenant_id_template_ref_key UNIQUE (tenant_id, template_ref);
CREATE INDEX idx_auto_reply_templates_resource_search_trgm ON auto_reply_templates USING gin (lower(((((((((id)::text || ' '::text) || (display_name)::text) || ' '::text) || (template_ref)::text) || ' '::text) || 'Auto reply from '::text) || (from_address)::text)) gin_trgm_ops);
CREATE INDEX idx_auto_reply_templates_tenant ON auto_reply_templates USING btree (tenant_id);
ALTER TABLE ONLY auto_reply_templates
    ADD CONSTRAINT auto_reply_templates_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- smtp_forward_destinations
CREATE TABLE smtp_forward_destinations (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    destination_ref character varying(100) NOT NULL,
    display_name character varying(255) NOT NULL,
    email_address character varying(320) NOT NULL,
    verification_status character varying(20) DEFAULT 'pending'::character varying NOT NULL,
    verification_method character varying(32),
    verified_at timestamp with time zone,
    verified_by_principal_id text,
    verification_reason text,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT smtp_forward_destinations_status_check CHECK (((verification_status)::text = ANY ((ARRAY['pending'::character varying, 'verified'::character varying])::text[]))),
    CONSTRAINT smtp_forward_destinations_verification_check CHECK (((((verification_status)::text = 'pending'::text) AND (verification_method IS NULL) AND (verified_at IS NULL) AND (verified_by_principal_id IS NULL) AND (verification_reason IS NULL)) OR (((verification_status)::text = 'verified'::text) AND (verified_at IS NOT NULL) AND ((((verification_method)::text = 'email'::text) AND (verified_by_principal_id IS NULL) AND (verification_reason IS NULL)) OR (((verification_method)::text = 'platform_override'::text) AND (verified_by_principal_id IS NOT NULL) AND (NULLIF(btrim(verification_reason), ''::text) IS NOT NULL) AND (char_length(verification_reason) <= 1024))))))
);
ALTER TABLE ONLY smtp_forward_destinations
    ADD CONSTRAINT smtp_forward_destinations_pkey PRIMARY KEY (id);
ALTER TABLE ONLY smtp_forward_destinations
    ADD CONSTRAINT smtp_forward_destinations_tenant_id_destination_ref_key UNIQUE (tenant_id, destination_ref);
CREATE INDEX idx_smtp_forward_destinations_tenant ON smtp_forward_destinations USING btree (tenant_id);
CREATE UNIQUE INDEX smtp_forward_destinations_tenant_email_address_key ON smtp_forward_destinations USING btree (tenant_id, lower((email_address)::text));
ALTER TABLE ONLY smtp_forward_destinations
    ADD CONSTRAINT smtp_forward_destinations_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- smtp_relays
CREATE TABLE smtp_relays (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    relay_ref character varying(100) NOT NULL,
    display_name character varying(255) NOT NULL,
    vault_path text NOT NULL,
    is_active boolean DEFAULT true,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    secret_present boolean DEFAULT true NOT NULL,
    secret_updated_at timestamp with time zone
);
ALTER TABLE ONLY smtp_relays
    ADD CONSTRAINT smtp_relays_pkey PRIMARY KEY (id);
ALTER TABLE ONLY smtp_relays
    ADD CONSTRAINT smtp_relays_tenant_id_relay_ref_key UNIQUE (tenant_id, relay_ref);
CREATE INDEX idx_smtp_relays_resource_search_trgm ON smtp_relays USING gin (lower((((((((id)::text || ' '::text) || (display_name)::text) || ' '::text) || (relay_ref)::text) || ' '::text) ||
CASE
    WHEN is_active THEN 'Active SMTP relay'::text
    ELSE 'Inactive SMTP relay'::text
END)) gin_trgm_ops);
CREATE INDEX idx_smtp_relays_tenant ON smtp_relays USING btree (tenant_id);
ALTER TABLE ONLY smtp_relays
    ADD CONSTRAINT smtp_relays_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- storage_integrations
CREATE TABLE storage_integrations (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    storage_ref character varying(100) NOT NULL,
    display_name character varying(255) NOT NULL,
    vault_path text NOT NULL,
    is_active boolean DEFAULT true,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    secret_present boolean DEFAULT true NOT NULL,
    secret_updated_at timestamp with time zone
);
ALTER TABLE ONLY storage_integrations
    ADD CONSTRAINT storage_integrations_pkey PRIMARY KEY (id);
ALTER TABLE ONLY storage_integrations
    ADD CONSTRAINT storage_integrations_tenant_id_storage_ref_key UNIQUE (tenant_id, storage_ref);
CREATE INDEX idx_storage_integrations_resource_search_trgm ON storage_integrations USING gin (lower((((((((id)::text || ' '::text) || (display_name)::text) || ' '::text) || (storage_ref)::text) || ' '::text) ||
CASE
    WHEN is_active THEN 'Active object storage'::text
    ELSE 'Inactive object storage'::text
END)) gin_trgm_ops);
CREATE INDEX idx_storage_integrations_tenant ON storage_integrations USING btree (tenant_id);
ALTER TABLE ONLY storage_integrations
    ADD CONSTRAINT storage_integrations_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- webhook_endpoints
CREATE TABLE webhook_endpoints (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    webhook_ref character varying(100) NOT NULL,
    display_name character varying(255) NOT NULL,
    target_url text NOT NULL,
    signing_kid character varying(100) NOT NULL,
    vault_path text NOT NULL,
    is_active boolean DEFAULT true NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    secret_present boolean DEFAULT true NOT NULL,
    secret_updated_at timestamp with time zone,
    credential_header character varying(100),
    credential_vault_path text,
    CONSTRAINT webhook_endpoints_credential_complete CHECK (((credential_header IS NULL) = (credential_vault_path IS NULL))),
    CONSTRAINT webhook_endpoints_target_url_check CHECK ((target_url ~ '^https://'::text)),
    CONSTRAINT webhook_endpoints_webhook_ref_check CHECK (((webhook_ref)::text ~ '^[A-Za-z0-9][A-Za-z0-9._-]*$'::text))
);
ALTER TABLE ONLY webhook_endpoints
    ADD CONSTRAINT webhook_endpoints_pkey PRIMARY KEY (id);
ALTER TABLE ONLY webhook_endpoints
    ADD CONSTRAINT webhook_endpoints_tenant_id_webhook_ref_key UNIQUE (tenant_id, webhook_ref);
CREATE INDEX idx_webhook_endpoints_resource_search_trgm ON webhook_endpoints USING gin (lower((((((((id)::text || ' '::text) || (display_name)::text) || ' '::text) || (webhook_ref)::text) || ' '::text) ||
CASE
    WHEN is_active THEN 'Active webhook endpoint'::text
    ELSE 'Inactive webhook endpoint'::text
END)) gin_trgm_ops);
CREATE INDEX idx_webhook_endpoints_tenant ON webhook_endpoints USING btree (tenant_id, created_at DESC, id DESC);
ALTER TABLE ONLY webhook_endpoints
    ADD CONSTRAINT webhook_endpoints_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- global_suppression_list
CREATE TABLE global_suppression_list (
    email_address character varying(255) NOT NULL,
    reason character varying(50),
    added_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    source character varying(50),
    source_event_id uuid,
    feedback_count bigint DEFAULT 0 NOT NULL,
    last_feedback_at timestamp with time zone,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    canonical_email_address character varying(255) NOT NULL,
    CONSTRAINT global_suppression_canonical_lowercase_check CHECK (((canonical_email_address)::text = lower((canonical_email_address)::text))),
    CONSTRAINT global_suppression_email_lowercase_check CHECK (((email_address)::text = lower((email_address)::text))),
    CONSTRAINT global_suppression_list_reason_check CHECK (((reason)::text = ANY ((ARRAY['hard_bounce'::character varying, 'spam_complaint'::character varying, 'policy_violation'::character varying])::text[])))
);
ALTER TABLE ONLY global_suppression_list
    ADD CONSTRAINT global_suppression_list_pkey PRIMARY KEY (email_address);
CREATE UNIQUE INDEX global_suppression_list_canonical_key ON global_suppression_list USING btree (canonical_email_address);

-- tenant_suppression_list
CREATE TABLE tenant_suppression_list (
    tenant_id uuid NOT NULL,
    email_address character varying(255) NOT NULL,
    reason character varying(50),
    added_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    source character varying(50),
    source_event_id uuid,
    feedback_count bigint DEFAULT 0 NOT NULL,
    last_feedback_at timestamp with time zone,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    canonical_email_address character varying(255) NOT NULL,
    CONSTRAINT tenant_suppression_canonical_lowercase_check CHECK (((canonical_email_address)::text = lower((canonical_email_address)::text))),
    CONSTRAINT tenant_suppression_email_lowercase_check CHECK (((email_address)::text = lower((email_address)::text))),
    CONSTRAINT tenant_suppression_list_reason_check CHECK (((reason)::text = ANY ((ARRAY['unsubscribe'::character varying, 'bounce'::character varying])::text[])))
);
ALTER TABLE ONLY tenant_suppression_list
    ADD CONSTRAINT tenant_suppression_list_pkey PRIMARY KEY (tenant_id, email_address);
CREATE INDEX idx_tenant_suppressions_email_trgm ON tenant_suppression_list USING gin (lower((email_address)::text) gin_trgm_ops);
CREATE INDEX idx_tenant_suppressions_resource_search_trgm ON tenant_suppression_list USING gin (lower((((((((email_address)::text || ' '::text) || (email_address)::text) || ' '::text) || (email_address)::text) || ' '::text) || (COALESCE(reason, 'Tenant suppression'::character varying))::text)) gin_trgm_ops);
CREATE UNIQUE INDEX tenant_suppression_list_canonical_key ON tenant_suppression_list USING btree (tenant_id, canonical_email_address);
ALTER TABLE ONLY tenant_suppression_list
    ADD CONSTRAINT tenant_suppression_list_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- ip_pools
CREATE TABLE ip_pools (
    id uuid DEFAULT uuidv7() NOT NULL,
    name character varying(100) NOT NULL,
    stream_type character varying(50) NOT NULL,
    status character varying(50) DEFAULT 'provisioning'::character varying NOT NULL,
    weight integer DEFAULT 100 NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT ip_pools_stream_type_check CHECK (((stream_type)::text = ANY ((ARRAY['transactional'::character varying, 'marketing'::character varying, 'system'::character varying])::text[]))),
    CONSTRAINT ip_pools_status_check CHECK (((status)::text = ANY ((ARRAY['provisioning'::character varying, 'active'::character varying, 'paused'::character varying, 'draining'::character varying])::text[]))),
    CONSTRAINT ip_pools_weight_check CHECK ((weight > 0))
);
ALTER TABLE ONLY ip_pools
    ADD CONSTRAINT ip_pools_name_key UNIQUE (name);
ALTER TABLE ONLY ip_pools
    ADD CONSTRAINT ip_pools_pkey PRIMARY KEY (id);
CREATE INDEX ip_pools_active_stream_type_idx ON ip_pools USING btree (stream_type, id) WHERE ((status)::text = 'active'::text);

-- ip_addresses
CREATE TABLE ip_addresses (
    id uuid DEFAULT uuidv7() NOT NULL,
    ip_address inet NOT NULL,
    bind_address inet,
    agent_id uuid,
    ptr_hostname text,
    fcrdns_checked_at timestamp with time zone,
    pool_id uuid,
    status character varying(50) DEFAULT 'provisioning'::character varying NOT NULL,
    pause_reason text,
    warmup_schedule_id uuid,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    warmup_started_at timestamp with time zone,
    last_sent_at timestamp with time zone,
    sent_today bigint DEFAULT 0 NOT NULL,
    sent_today_date date,
    CONSTRAINT ip_addresses_status_check CHECK (((status)::text = ANY ((ARRAY['provisioning'::character varying, 'active'::character varying, 'paused'::character varying])::text[]))),
    CONSTRAINT ip_addresses_active_check CHECK ((((status)::text <> 'active'::text) OR ((pool_id IS NOT NULL) AND (agent_id IS NOT NULL) AND (ptr_hostname IS NOT NULL) AND (fcrdns_checked_at IS NOT NULL)))),
    CONSTRAINT ip_addresses_paused_reason_check CHECK ((((status)::text = 'paused'::text) = (pause_reason IS NOT NULL))),
    CONSTRAINT ip_addresses_sent_today_check CHECK ((sent_today >= 0))
);
ALTER TABLE ONLY ip_addresses
    ADD CONSTRAINT ip_addresses_ip_address_key UNIQUE (ip_address);
ALTER TABLE ONLY ip_addresses
    ADD CONSTRAINT ip_addresses_pkey PRIMARY KEY (id);
CREATE INDEX ip_addresses_active_pool_id_idx ON ip_addresses USING btree (pool_id) WHERE ((status)::text = 'active'::text);
ALTER TABLE ONLY ip_addresses
    ADD CONSTRAINT ip_addresses_pool_id_fkey FOREIGN KEY (pool_id) REFERENCES ip_pools(id) ON DELETE RESTRICT;

-- global_mta_rate_limit_overrides
CREATE TABLE global_mta_rate_limit_overrides (
    singleton boolean DEFAULT true NOT NULL,
    message_rate_per_minute double precision CONSTRAINT global_mta_rate_limit_override_message_rate_per_minute_not_null NOT NULL,
    recipient_rate_per_minute double precision CONSTRAINT global_mta_rate_limit_overri_recipient_rate_per_minute_not_null NOT NULL,
    task_rate_per_minute double precision NOT NULL,
    burst integer NOT NULL,
    max_concurrency integer NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT global_mta_rate_limit_overrides_burst_check CHECK ((burst > 0)),
    CONSTRAINT global_mta_rate_limit_overrides_max_concurrency_check CHECK ((max_concurrency > 0)),
    CONSTRAINT global_mta_rate_limit_overrides_message_rate_per_minute_check CHECK ((message_rate_per_minute > (0)::double precision)),
    CONSTRAINT global_mta_rate_limit_overrides_recipient_rate_per_minute_check CHECK ((recipient_rate_per_minute > (0)::double precision)),
    CONSTRAINT global_mta_rate_limit_overrides_singleton_check CHECK (singleton),
    CONSTRAINT global_mta_rate_limit_overrides_task_rate_per_minute_check CHECK ((task_rate_per_minute > (0)::double precision))
);
ALTER TABLE ONLY global_mta_rate_limit_overrides
    ADD CONSTRAINT global_mta_rate_limit_overrides_pkey PRIMARY KEY (singleton);

-- tenant_mta_rate_limit_overrides
CREATE TABLE tenant_mta_rate_limit_overrides (
    tenant_id uuid NOT NULL,
    message_rate_per_minute double precision CONSTRAINT tenant_mta_rate_limit_override_message_rate_per_minute_not_null NOT NULL,
    recipient_rate_per_minute double precision CONSTRAINT tenant_mta_rate_limit_overri_recipient_rate_per_minute_not_null NOT NULL,
    task_rate_per_minute double precision NOT NULL,
    burst integer NOT NULL,
    max_concurrency integer NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT tenant_mta_rate_limit_overrides_burst_check CHECK ((burst > 0)),
    CONSTRAINT tenant_mta_rate_limit_overrides_max_concurrency_check CHECK ((max_concurrency > 0)),
    CONSTRAINT tenant_mta_rate_limit_overrides_message_rate_per_minute_check CHECK ((message_rate_per_minute > (0)::double precision)),
    CONSTRAINT tenant_mta_rate_limit_overrides_recipient_rate_per_minute_check CHECK ((recipient_rate_per_minute > (0)::double precision)),
    CONSTRAINT tenant_mta_rate_limit_overrides_task_rate_per_minute_check CHECK ((task_rate_per_minute > (0)::double precision))
);
ALTER TABLE ONLY tenant_mta_rate_limit_overrides
    ADD CONSTRAINT tenant_mta_rate_limit_overrides_pkey PRIMARY KEY (tenant_id);
ALTER TABLE ONLY tenant_mta_rate_limit_overrides
    ADD CONSTRAINT tenant_mta_rate_limit_overrides_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- control_plane_operation_rate_limits
CREATE TABLE control_plane_operation_rate_limits (
    operation_id text NOT NULL,
    requests_per_minute double precision CONSTRAINT control_plane_operation_rate_limit_requests_per_minute_not_null NOT NULL,
    burst integer NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT control_plane_operation_rate_limits_burst_check CHECK ((burst > 0)),
    CONSTRAINT control_plane_operation_rate_limits_operation_id_check CHECK (((operation_id <> ''::text) AND (operation_id = btrim(operation_id)))),
    CONSTRAINT control_plane_operation_rate_limits_requests_per_minute_check CHECK (((requests_per_minute >= (0.000001)::double precision) AND (requests_per_minute < 'Infinity'::double precision)))
);
ALTER TABLE ONLY control_plane_operation_rate_limits
    ADD CONSTRAINT control_plane_operation_rate_limits_pkey PRIMARY KEY (operation_id);

-- tenant_control_plane_operation_rate_limit_overrides
CREATE TABLE tenant_control_plane_operation_rate_limit_overrides (
    tenant_id uuid CONSTRAINT tenant_control_plane_operation_rate_limit_ov_tenant_id_not_null NOT NULL,
    operation_id text CONSTRAINT tenant_control_plane_operation_rate_limit_operation_id_not_null NOT NULL,
    requests_per_minute double precision CONSTRAINT tenant_control_plane_operation_rat_requests_per_minute_not_null NOT NULL,
    burst integer CONSTRAINT tenant_control_plane_operation_rate_limit_overri_burst_not_null NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP CONSTRAINT tenant_control_plane_operation_rate_limit_o_created_at_not_null NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP CONSTRAINT tenant_control_plane_operation_rate_limit_o_updated_at_not_null NOT NULL,
    CONSTRAINT tenant_control_plane_operation_rate_l_requests_per_minute_check CHECK (((requests_per_minute >= (0.000001)::double precision) AND (requests_per_minute < 'Infinity'::double precision))),
    CONSTRAINT tenant_control_plane_operation_rate_limit_overrides_burst_check CHECK ((burst > 0))
);
ALTER TABLE ONLY tenant_control_plane_operation_rate_limit_overrides
    ADD CONSTRAINT tenant_control_plane_operation_rate_limit_overrides_pkey PRIMARY KEY (tenant_id, operation_id);
CREATE INDEX idx_tenant_control_plane_operation_rate_limit_overrides_operati ON tenant_control_plane_operation_rate_limit_overrides USING btree (operation_id);
ALTER TABLE ONLY tenant_control_plane_operation_rate_limit_overrides
    ADD CONSTRAINT tenant_control_plane_operation_rate_limit_ove_operation_id_fkey FOREIGN KEY (operation_id) REFERENCES control_plane_operation_rate_limits(operation_id) ON DELETE CASCADE;
ALTER TABLE ONLY tenant_control_plane_operation_rate_limit_overrides
    ADD CONSTRAINT tenant_control_plane_operation_rate_limit_overri_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- limit_profiles
CREATE TABLE limit_profiles (
    id uuid DEFAULT uuidv7() NOT NULL,
    profile_ref character varying(100) NOT NULL,
    display_name character varying(255) NOT NULL,
    description text,
    is_active boolean DEFAULT true NOT NULL,
    is_default boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT limit_profile_default_must_be_active CHECK (((NOT is_default) OR is_active)),
    CONSTRAINT limit_profiles_profile_ref_check CHECK (((profile_ref)::text ~ '^[A-Za-z0-9][A-Za-z0-9._-]*$'::text))
);
ALTER TABLE ONLY limit_profiles
    ADD CONSTRAINT limit_profiles_pkey PRIMARY KEY (id);
ALTER TABLE ONLY limit_profiles
    ADD CONSTRAINT limit_profiles_profile_ref_key UNIQUE (profile_ref);
CREATE UNIQUE INDEX idx_limit_profiles_one_default ON limit_profiles USING btree (is_default) WHERE is_default;

-- limit_profile_limits
CREATE TABLE limit_profile_limits (
    profile_id uuid NOT NULL,
    max_submission_listeners integer DEFAULT '-1'::integer NOT NULL,
    max_mta_listeners integer DEFAULT '-1'::integer NOT NULL,
    max_domains integer DEFAULT '-1'::integer NOT NULL,
    max_inbound_routes integer DEFAULT '-1'::integer NOT NULL,
    max_listener_credentials integer DEFAULT '-1'::integer NOT NULL,
    max_listener_credentials_per_listener integer DEFAULT '-1'::integer NOT NULL,
    max_script_source_bytes integer DEFAULT 131072 CONSTRAINT limit_profile_limits_max_routing_rules_not_null NOT NULL,
    max_script_revisions_per_listener integer DEFAULT 50 CONSTRAINT limit_profile_limits_max_routing_rules_per_listener_not_null NOT NULL,
    max_smtp_relays integer DEFAULT '-1'::integer NOT NULL,
    max_storage_integrations integer DEFAULT '-1'::integer NOT NULL,
    max_auto_reply_templates integer DEFAULT '-1'::integer NOT NULL,
    max_manual_tenant_suppressions integer DEFAULT '-1'::integer NOT NULL,
    max_dedicated_ip_leases integer DEFAULT '-1'::integer NOT NULL,
    max_dedicated_ip_addresses integer DEFAULT '-1'::integer NOT NULL,
    submission_base_recipient_rate_per_minute double precision DEFAULT 6000 CONSTRAINT limit_profile_limits_submission_base_recipient_rate_not_null NOT NULL,
    submission_burst integer DEFAULT 200 NOT NULL,
    submission_max_concurrency integer DEFAULT 50 NOT NULL,
    submission_min_rate_multiplier double precision DEFAULT 0.05 NOT NULL,
    mta_message_rate_per_minute double precision DEFAULT 600 NOT NULL,
    mta_recipient_rate_per_minute double precision DEFAULT 6000 NOT NULL,
    mta_task_rate_per_minute double precision DEFAULT 6000 NOT NULL,
    mta_burst integer DEFAULT 200 NOT NULL,
    mta_max_concurrency integer DEFAULT 50 NOT NULL,
    reputation_recovery_target_score integer DEFAULT 100 CONSTRAINT limit_profile_limits_reputation_recovery_target_sco_not_null NOT NULL,
    reputation_spam_complaint_weight integer DEFAULT 10 CONSTRAINT limit_profile_limits_reputation_spam_complaint_weig_not_null NOT NULL,
    reputation_policy_violation_weight integer DEFAULT 6 CONSTRAINT limit_profile_limits_reputation_policy_violation_we_not_null NOT NULL,
    reputation_hard_bounce_weight integer DEFAULT 3 NOT NULL,
    reputation_unsubscribe_weight integer DEFAULT 1 NOT NULL,
    reputation_negative_streak_bonus_cap integer DEFAULT 5 CONSTRAINT limit_profile_limits_reputation_negative_streak_bon_not_null NOT NULL,
    reputation_unsubscribe_window_seconds bigint DEFAULT 86400 CONSTRAINT limit_profile_limits_reputation_unsubscribe_window__not_null NOT NULL,
    reputation_unsubscribe_threshold bigint DEFAULT 5 CONSTRAINT limit_profile_limits_reputation_unsubscribe_thresho_not_null NOT NULL,
    reputation_recovery_quiet_period_seconds bigint DEFAULT 86400 CONSTRAINT limit_profile_limits_reputation_recovery_quiet_peri_not_null NOT NULL,
    reputation_recovery_successes_per_point bigint DEFAULT 100 CONSTRAINT limit_profile_limits_reputation_recovery_successes__not_null NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    max_recipient_sets integer DEFAULT 25 NOT NULL,
    max_recipient_set_members integer DEFAULT 10000 NOT NULL,
    max_recipient_set_members_per_set integer DEFAULT 5000 CONSTRAINT limit_profile_limits_max_recipient_set_members_per__not_null NOT NULL,
    max_http_endpoints integer DEFAULT '-1'::integer CONSTRAINT limit_profile_limits_max_webhook_endpoints_not_null NOT NULL,
    CONSTRAINT limit_profile_limits_max_listener_credentials_check CHECK ((max_listener_credentials >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_listener_credentials_per_listener_check CHECK ((max_listener_credentials_per_listener >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_auto_reply_templates_check CHECK ((max_auto_reply_templates >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_dedicated_ip_addresses_check CHECK ((max_dedicated_ip_addresses >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_dedicated_ip_leases_check CHECK ((max_dedicated_ip_leases >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_domains_check CHECK ((max_domains >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_inbound_routes_check CHECK ((max_inbound_routes >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_manual_tenant_suppressions_check CHECK ((max_manual_tenant_suppressions >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_mta_listeners_check CHECK ((max_mta_listeners >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_recipient_set_members_check CHECK ((max_recipient_set_members >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_recipient_set_members_per_set_check CHECK ((max_recipient_set_members_per_set >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_recipient_sets_check CHECK ((max_recipient_sets >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_routing_rules_check CHECK ((max_script_source_bytes >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_routing_rules_per_listener_check CHECK ((max_script_revisions_per_listener >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_smtp_relays_check CHECK ((max_smtp_relays >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_storage_integrations_check CHECK ((max_storage_integrations >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_submission_listeners_check CHECK ((max_submission_listeners >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_max_webhook_endpoints_check CHECK ((max_http_endpoints >= '-1'::integer)),
    CONSTRAINT limit_profile_limits_mta_burst_check CHECK ((mta_burst > 0)),
    CONSTRAINT limit_profile_limits_mta_max_concurrency_check CHECK ((mta_max_concurrency > 0)),
    CONSTRAINT limit_profile_limits_mta_message_rate_per_minute_check CHECK ((mta_message_rate_per_minute > (0)::double precision)),
    CONSTRAINT limit_profile_limits_mta_recipient_rate_per_minute_check CHECK ((mta_recipient_rate_per_minute > (0)::double precision)),
    CONSTRAINT limit_profile_limits_mta_task_rate_per_minute_check CHECK ((mta_task_rate_per_minute > (0)::double precision)),
    CONSTRAINT limit_profile_limits_reputation_hard_bounce_weight_check CHECK ((reputation_hard_bounce_weight >= 0)),
    CONSTRAINT limit_profile_limits_reputation_negative_streak_bonus__check CHECK ((reputation_negative_streak_bonus_cap >= 0)),
    CONSTRAINT limit_profile_limits_reputation_policy_violation_weigh_check CHECK ((reputation_policy_violation_weight >= 0)),
    CONSTRAINT limit_profile_limits_reputation_recovery_quiet_period__check CHECK ((reputation_recovery_quiet_period_seconds >= 0)),
    CONSTRAINT limit_profile_limits_reputation_recovery_successes_per_check CHECK ((reputation_recovery_successes_per_point > 0)),
    CONSTRAINT limit_profile_limits_reputation_recovery_target_score_check CHECK (((reputation_recovery_target_score >= 0) AND (reputation_recovery_target_score <= 100))),
    CONSTRAINT limit_profile_limits_reputation_spam_complaint_weight_check CHECK ((reputation_spam_complaint_weight >= 0)),
    CONSTRAINT limit_profile_limits_reputation_unsubscribe_threshold_check CHECK ((reputation_unsubscribe_threshold >= 0)),
    CONSTRAINT limit_profile_limits_reputation_unsubscribe_weight_check CHECK ((reputation_unsubscribe_weight >= 0)),
    CONSTRAINT limit_profile_limits_reputation_unsubscribe_window_sec_check CHECK ((reputation_unsubscribe_window_seconds > 0)),
    CONSTRAINT limit_profile_limits_script_revisions_min CHECK (((max_script_revisions_per_listener = '-1'::integer) OR (max_script_revisions_per_listener >= 2))),
    CONSTRAINT limit_profile_limits_script_source_cap CHECK (((max_script_source_bytes >= 1) AND (max_script_source_bytes <= 131072))),
    CONSTRAINT limit_profile_limits_submission_base_recipient_rate_pe_check CHECK ((submission_base_recipient_rate_per_minute > (0)::double precision)),
    CONSTRAINT limit_profile_limits_submission_burst_check CHECK ((submission_burst > 0)),
    CONSTRAINT limit_profile_limits_submission_max_concurrency_check CHECK ((submission_max_concurrency > 0)),
    CONSTRAINT limit_profile_limits_submission_min_rate_multiplier_check CHECK (((submission_min_rate_multiplier >= (0)::double precision) AND (submission_min_rate_multiplier <= (1)::double precision)))
);
ALTER TABLE ONLY limit_profile_limits
    ADD CONSTRAINT limit_profile_limits_pkey PRIMARY KEY (profile_id);
ALTER TABLE ONLY limit_profile_limits
    ADD CONSTRAINT limit_profile_limits_profile_id_fkey FOREIGN KEY (profile_id) REFERENCES limit_profiles(id) ON DELETE CASCADE;

-- tenant_limit_profiles
CREATE TABLE tenant_limit_profiles (
    tenant_id uuid NOT NULL,
    profile_id uuid NOT NULL,
    assigned_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL
);
ALTER TABLE ONLY tenant_limit_profiles
    ADD CONSTRAINT tenant_limit_profiles_pkey PRIMARY KEY (tenant_id);
CREATE INDEX idx_tenant_limit_profiles_profile ON tenant_limit_profiles USING btree (profile_id);
ALTER TABLE ONLY tenant_limit_profiles
    ADD CONSTRAINT tenant_limit_profiles_profile_id_fkey FOREIGN KEY (profile_id) REFERENCES limit_profiles(id) ON DELETE RESTRICT;
ALTER TABLE ONLY tenant_limit_profiles
    ADD CONSTRAINT tenant_limit_profiles_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- tenant_limit_overrides
CREATE TABLE tenant_limit_overrides (
    tenant_id uuid NOT NULL,
    max_submission_listeners integer,
    max_mta_listeners integer,
    max_domains integer,
    max_inbound_routes integer,
    max_listener_credentials integer,
    max_listener_credentials_per_listener integer,
    max_script_source_bytes integer,
    max_script_revisions_per_listener integer,
    max_smtp_relays integer,
    max_storage_integrations integer,
    max_auto_reply_templates integer,
    max_manual_tenant_suppressions integer,
    max_dedicated_ip_leases integer,
    max_dedicated_ip_addresses integer,
    submission_base_recipient_rate_per_minute double precision,
    submission_burst integer,
    submission_max_concurrency integer,
    submission_min_rate_multiplier double precision,
    mta_message_rate_per_minute double precision,
    mta_recipient_rate_per_minute double precision,
    mta_task_rate_per_minute double precision,
    mta_burst integer,
    mta_max_concurrency integer,
    reputation_recovery_target_score integer,
    reputation_spam_complaint_weight integer,
    reputation_policy_violation_weight integer,
    reputation_hard_bounce_weight integer,
    reputation_unsubscribe_weight integer,
    reputation_negative_streak_bonus_cap integer,
    reputation_unsubscribe_window_seconds bigint,
    reputation_unsubscribe_threshold bigint,
    reputation_recovery_quiet_period_seconds bigint,
    reputation_recovery_successes_per_point bigint,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    max_recipient_sets integer,
    max_recipient_set_members integer,
    max_recipient_set_members_per_set integer,
    max_http_endpoints integer,
    CONSTRAINT tenant_limit_overrides_max_listener_credentials_check CHECK ((max_listener_credentials >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_listener_credentials_per_listener_check CHECK ((max_listener_credentials_per_listener >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_auto_reply_templates_check CHECK ((max_auto_reply_templates >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_dedicated_ip_addresses_check CHECK ((max_dedicated_ip_addresses >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_dedicated_ip_leases_check CHECK ((max_dedicated_ip_leases >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_domains_check CHECK ((max_domains >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_inbound_routes_check CHECK ((max_inbound_routes >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_manual_tenant_suppressions_check CHECK ((max_manual_tenant_suppressions >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_mta_listeners_check CHECK ((max_mta_listeners >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_recipient_set_members_check CHECK ((max_recipient_set_members >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_recipient_set_members_per__check CHECK ((max_recipient_set_members_per_set >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_recipient_sets_check CHECK ((max_recipient_sets >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_routing_rules_check CHECK ((max_script_source_bytes >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_routing_rules_per_listener_check CHECK ((max_script_revisions_per_listener >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_smtp_relays_check CHECK ((max_smtp_relays >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_storage_integrations_check CHECK ((max_storage_integrations >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_submission_listeners_check CHECK ((max_submission_listeners >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_max_webhook_endpoints_check CHECK ((max_http_endpoints >= '-1'::integer)),
    CONSTRAINT tenant_limit_overrides_mta_burst_check CHECK ((mta_burst > 0)),
    CONSTRAINT tenant_limit_overrides_mta_max_concurrency_check CHECK ((mta_max_concurrency > 0)),
    CONSTRAINT tenant_limit_overrides_mta_message_rate_per_minute_check CHECK ((mta_message_rate_per_minute > (0)::double precision)),
    CONSTRAINT tenant_limit_overrides_mta_recipient_rate_per_minute_check CHECK ((mta_recipient_rate_per_minute > (0)::double precision)),
    CONSTRAINT tenant_limit_overrides_mta_task_rate_per_minute_check CHECK ((mta_task_rate_per_minute > (0)::double precision)),
    CONSTRAINT tenant_limit_overrides_reputation_hard_bounce_weight_check CHECK ((reputation_hard_bounce_weight >= 0)),
    CONSTRAINT tenant_limit_overrides_reputation_negative_streak_bon_check CHECK ((reputation_negative_streak_bonus_cap >= 0)),
    CONSTRAINT tenant_limit_overrides_reputation_policy_violation_we_check CHECK ((reputation_policy_violation_weight >= 0)),
    CONSTRAINT tenant_limit_overrides_reputation_recovery_quiet_peri_check CHECK ((reputation_recovery_quiet_period_seconds >= 0)),
    CONSTRAINT tenant_limit_overrides_reputation_recovery_successes__check CHECK ((reputation_recovery_successes_per_point > 0)),
    CONSTRAINT tenant_limit_overrides_reputation_recovery_target_sco_check CHECK (((reputation_recovery_target_score >= 0) AND (reputation_recovery_target_score <= 100))),
    CONSTRAINT tenant_limit_overrides_reputation_spam_complaint_weig_check CHECK ((reputation_spam_complaint_weight >= 0)),
    CONSTRAINT tenant_limit_overrides_reputation_unsubscribe_thresho_check CHECK ((reputation_unsubscribe_threshold >= 0)),
    CONSTRAINT tenant_limit_overrides_reputation_unsubscribe_weight_check CHECK ((reputation_unsubscribe_weight >= 0)),
    CONSTRAINT tenant_limit_overrides_reputation_unsubscribe_window__check CHECK ((reputation_unsubscribe_window_seconds > 0)),
    CONSTRAINT tenant_limit_overrides_script_revisions_min CHECK (((max_script_revisions_per_listener IS NULL) OR (max_script_revisions_per_listener = '-1'::integer) OR (max_script_revisions_per_listener >= 2))),
    CONSTRAINT tenant_limit_overrides_script_source_cap CHECK (((max_script_source_bytes IS NULL) OR ((max_script_source_bytes >= 1) AND (max_script_source_bytes <= 131072)))),
    CONSTRAINT tenant_limit_overrides_submission_base_recipient_rate_check CHECK ((submission_base_recipient_rate_per_minute > (0)::double precision)),
    CONSTRAINT tenant_limit_overrides_submission_burst_check CHECK ((submission_burst > 0)),
    CONSTRAINT tenant_limit_overrides_submission_max_concurrency_check CHECK ((submission_max_concurrency > 0)),
    CONSTRAINT tenant_limit_overrides_submission_min_rate_multiplier_check CHECK (((submission_min_rate_multiplier >= (0)::double precision) AND (submission_min_rate_multiplier <= (1)::double precision)))
);
ALTER TABLE ONLY tenant_limit_overrides
    ADD CONSTRAINT tenant_limit_overrides_pkey PRIMARY KEY (tenant_id);
ALTER TABLE ONLY tenant_limit_overrides
    ADD CONSTRAINT tenant_limit_overrides_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- tenant_reputation_states
CREATE TABLE tenant_reputation_states (
    tenant_id uuid NOT NULL,
    score integer DEFAULT 100 NOT NULL,
    consecutive_negative_count integer DEFAULT 0 NOT NULL,
    successful_delivery_count bigint DEFAULT 0 NOT NULL,
    successes_since_negative bigint DEFAULT 0 NOT NULL,
    negative_feedback_count bigint DEFAULT 0 NOT NULL,
    last_positive_at timestamp with time zone,
    last_negative_at timestamp with time zone,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT tenant_reputation_states_consecutive_negative_count_check CHECK ((consecutive_negative_count >= 0)),
    CONSTRAINT tenant_reputation_states_negative_feedback_count_check CHECK ((negative_feedback_count >= 0)),
    CONSTRAINT tenant_reputation_states_score_check CHECK (((score >= 0) AND (score <= 100))),
    CONSTRAINT tenant_reputation_states_successes_since_negative_check CHECK ((successes_since_negative >= 0)),
    CONSTRAINT tenant_reputation_states_successful_delivery_count_check CHECK ((successful_delivery_count >= 0))
);
ALTER TABLE ONLY tenant_reputation_states
    ADD CONSTRAINT tenant_reputation_states_pkey PRIMARY KEY (tenant_id);
ALTER TABLE ONLY tenant_reputation_states
    ADD CONSTRAINT tenant_reputation_states_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- workflow_jobs
CREATE TABLE workflow_jobs (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid,
    job_type character varying(100) NOT NULL,
    status character varying(32) DEFAULT 'pending'::character varying NOT NULL,
    payload jsonb DEFAULT '{}'::jsonb NOT NULL,
    attempt_count integer DEFAULT 0 NOT NULL,
    max_attempts integer DEFAULT 25 NOT NULL,
    available_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    locked_at timestamp with time zone,
    locked_by text,
    last_error text,
    completed_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    resource_type text,
    resource_id text,
    dedupe_key text,
    trigger_source character varying(32) DEFAULT 'api'::character varying NOT NULL,
    CONSTRAINT workflow_jobs_attempt_count_check CHECK ((attempt_count >= 0)),
    CONSTRAINT workflow_jobs_max_attempts_check CHECK ((max_attempts > 0)),
    CONSTRAINT workflow_jobs_status_check CHECK (((status)::text = ANY ((ARRAY['pending'::character varying, 'running'::character varying, 'succeeded'::character varying, 'failed'::character varying, 'cancelled'::character varying])::text[]))),
    CONSTRAINT workflow_jobs_trigger_source_check CHECK (((trigger_source)::text = ANY ((ARRAY['api'::character varying, 'periodic'::character varying, 'nats'::character varying, 'manual'::character varying])::text[])))
);
ALTER TABLE ONLY workflow_jobs
    ADD CONSTRAINT workflow_jobs_pkey PRIMARY KEY (id);
CREATE UNIQUE INDEX idx_workflow_jobs_active_dedupe ON workflow_jobs USING btree (job_type, dedupe_key) WHERE ((dedupe_key IS NOT NULL) AND (((status)::text = ANY ((ARRAY['pending'::character varying, 'running'::character varying])::text[])) OR (((status)::text = 'failed'::text) AND (attempt_count < max_attempts))));
CREATE INDEX idx_workflow_jobs_available ON workflow_jobs USING btree (status, available_at);
CREATE INDEX idx_workflow_jobs_resource ON workflow_jobs USING btree (resource_type, resource_id, created_at);
CREATE INDEX idx_workflow_jobs_tenant ON workflow_jobs USING btree (tenant_id, created_at);
ALTER TABLE ONLY workflow_jobs
    ADD CONSTRAINT workflow_jobs_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE SET NULL;

-- secret_cleanup_jobs
CREATE TABLE secret_cleanup_jobs (
    vault_path text NOT NULL,
    resource_kind character varying(64) NOT NULL,
    status character varying(16) DEFAULT 'pending'::character varying NOT NULL,
    attempt_count integer DEFAULT 0 NOT NULL,
    available_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    locked_at timestamp with time zone,
    last_error text,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT secret_cleanup_jobs_attempt_count_check CHECK ((attempt_count >= 0)),
    CONSTRAINT secret_cleanup_jobs_status_check CHECK (((status)::text = ANY ((ARRAY['pending'::character varying, 'running'::character varying])::text[])))
);
ALTER TABLE ONLY secret_cleanup_jobs
    ADD CONSTRAINT secret_cleanup_jobs_pkey PRIMARY KEY (vault_path);
CREATE INDEX secret_cleanup_jobs_due ON secret_cleanup_jobs USING btree (available_at, created_at) WHERE ((status)::text = 'pending'::text);

-- audit_log
CREATE TABLE audit_log (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid,
    actor_id text NOT NULL,
    actor_kind character varying(32) NOT NULL,
    action text NOT NULL,
    resource_type text NOT NULL,
    resource_id text,
    status character varying(32) NOT NULL,
    details jsonb DEFAULT '{}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT audit_log_actor_kind_check CHECK (((actor_kind)::text = ANY ((ARRAY['human'::character varying, 'machine'::character varying, 'system'::character varying])::text[]))),
    CONSTRAINT audit_log_status_check CHECK (((status)::text = ANY ((ARRAY['success'::character varying, 'failure'::character varying])::text[])))
);
ALTER TABLE ONLY audit_log
    ADD CONSTRAINT audit_log_pkey PRIMARY KEY (id);
CREATE INDEX idx_audit_log_action ON audit_log USING btree (action, created_at);
CREATE INDEX idx_audit_log_search_trgm ON audit_log USING gin (lower(((((((actor_id || ' '::text) || action) || ' '::text) || resource_type) || ' '::text) || COALESCE(resource_id, ''::text))) gin_trgm_ops);
CREATE INDEX idx_audit_log_tenant ON audit_log USING btree (tenant_id, created_at);
CREATE INDEX idx_audit_log_tenant_resource_created ON audit_log USING btree (tenant_id, resource_type, created_at DESC, id DESC);
CREATE INDEX idx_audit_log_tenant_status_created ON audit_log USING btree (tenant_id, status, created_at DESC, id DESC);
ALTER TABLE ONLY audit_log
    ADD CONSTRAINT audit_log_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE SET NULL;

-- system_mail_jobs
CREATE TABLE system_mail_jobs (
    id uuid DEFAULT uuidv7() NOT NULL,
    kind character varying(64) NOT NULL,
    dedupe_key text NOT NULL,
    tenant_id uuid,
    tenant_slug character varying(63),
    recipient character varying(320) NOT NULL,
    payload jsonb DEFAULT '{}'::jsonb NOT NULL,
    resource_type text,
    resource_id text,
    token_hash bytea,
    token_expires_at timestamp with time zone,
    status character varying(20) DEFAULT 'queued'::character varying NOT NULL,
    attempt_count integer DEFAULT 0 NOT NULL,
    max_attempts integer DEFAULT 10 NOT NULL,
    available_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    locked_at timestamp with time zone,
    sent_at timestamp with time zone,
    last_error_category character varying(64),
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT system_mail_jobs_attempt_count_check CHECK ((attempt_count >= 0)),
    CONSTRAINT system_mail_jobs_dedupe_key_check CHECK ((btrim(dedupe_key) <> ''::text)),
    CONSTRAINT system_mail_jobs_kind_check CHECK ((btrim((kind)::text) <> ''::text)),
    CONSTRAINT system_mail_jobs_max_attempts_check CHECK ((max_attempts > 0)),
    CONSTRAINT system_mail_jobs_recipient_check CHECK ((btrim((recipient)::text) <> ''::text)),
    CONSTRAINT system_mail_jobs_sent_check CHECK (((((status)::text = 'sent'::text) AND (sent_at IS NOT NULL)) OR ((status)::text <> 'sent'::text))),
    CONSTRAINT system_mail_jobs_status_check CHECK (((status)::text = ANY ((ARRAY['queued'::character varying, 'sending'::character varying, 'retry'::character varying, 'sent'::character varying, 'failed'::character varying, 'cancelled'::character varying])::text[]))),
    CONSTRAINT system_mail_jobs_token_check CHECK ((((token_hash IS NULL) AND (token_expires_at IS NULL)) OR ((token_hash IS NOT NULL) AND (token_expires_at IS NOT NULL))))
);
ALTER TABLE ONLY system_mail_jobs
    ADD CONSTRAINT system_mail_jobs_pkey PRIMARY KEY (id);
CREATE INDEX system_mail_jobs_claim ON system_mail_jobs USING btree (status, available_at, created_at) WHERE ((status)::text = ANY ((ARRAY['queued'::character varying, 'retry'::character varying, 'sending'::character varying])::text[]));
CREATE UNIQUE INDEX system_mail_jobs_kind_dedupe_key ON system_mail_jobs USING btree (kind, dedupe_key);
CREATE INDEX system_mail_jobs_resource ON system_mail_jobs USING btree (resource_type, resource_id, created_at);
CREATE INDEX system_mail_jobs_tenant ON system_mail_jobs USING btree (tenant_id, created_at);
CREATE UNIQUE INDEX system_mail_jobs_token_hash ON system_mail_jobs USING btree (token_hash) WHERE (token_hash IS NOT NULL);
ALTER TABLE ONLY system_mail_jobs
    ADD CONSTRAINT system_mail_jobs_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE SET NULL;

-- dedicated_ip_leases
CREATE TABLE dedicated_ip_leases (
    tenant_id uuid NOT NULL,
    pool_id uuid NOT NULL,
    assigned_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    ref character varying(100) NOT NULL,
    CONSTRAINT dedicated_ip_leases_ref_format CHECK (((ref)::text ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$'::text))
);
ALTER TABLE ONLY dedicated_ip_leases
    ADD CONSTRAINT dedicated_ip_leases_pkey PRIMARY KEY (tenant_id, pool_id);
ALTER TABLE ONLY dedicated_ip_leases
    ADD CONSTRAINT dedicated_ip_leases_pool_id_key UNIQUE (pool_id);
ALTER TABLE ONLY dedicated_ip_leases
    ADD CONSTRAINT dedicated_ip_leases_tenant_ref_unique UNIQUE (tenant_id, ref);
ALTER TABLE ONLY dedicated_ip_leases
    ADD CONSTRAINT dedicated_ip_leases_pool_id_fkey FOREIGN KEY (pool_id) REFERENCES ip_pools(id) ON DELETE CASCADE;
ALTER TABLE ONLY dedicated_ip_leases
    ADD CONSTRAINT dedicated_ip_leases_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- listeners
CREATE TABLE listeners (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    listener_type character varying(50) NOT NULL,
    stream_type character varying(50) NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    rspamd_scanning_enabled boolean DEFAULT false NOT NULL,
    display_name character varying(255) NOT NULL,
    notifications_enabled boolean DEFAULT false NOT NULL,
    active_script_revision_id uuid,
    script_body_access boolean DEFAULT false NOT NULL,
    CONSTRAINT listeners_listener_type_check CHECK (((listener_type)::text = ANY ((ARRAY['submission'::character varying, 'mta'::character varying])::text[]))),
    CONSTRAINT listeners_rspamd_scanning_mta_only_check CHECK ((((listener_type)::text = 'mta'::text) OR (rspamd_scanning_enabled = false))),
    CONSTRAINT listeners_stream_type_check CHECK (((stream_type)::text = ANY ((ARRAY['transactional'::character varying, 'marketing'::character varying, 'system'::character varying])::text[])))
);
ALTER TABLE ONLY listeners
    ADD CONSTRAINT listeners_pkey PRIMARY KEY (id);
ALTER TABLE ONLY listeners
    ADD CONSTRAINT listeners_tenant_id_id_unique UNIQUE (tenant_id, id);
CREATE INDEX idx_listeners_resource_search_trgm ON listeners USING gin (lower((((((((((id)::text || ' '::text) || (display_name)::text) || ' '::text) || (id)::text) || ' '::text) || initcap((stream_type)::text)) || ' · '::text) || (listener_type)::text)) gin_trgm_ops);
CREATE INDEX idx_listeners_search_trgm ON listeners USING gin (lower((((display_name)::text || ' '::text) || (id)::text)) gin_trgm_ops);
CREATE INDEX idx_listeners_tenant_filters ON listeners USING btree (tenant_id, listener_type, stream_type, rspamd_scanning_enabled);
ALTER TABLE ONLY listeners
    ADD CONSTRAINT listeners_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- listener_scripts
CREATE TABLE listener_scripts (
    id uuid DEFAULT uuidv7() NOT NULL,
    listener_id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    revision integer NOT NULL,
    source text NOT NULL,
    bytecode bytea,
    source_sha256 character(64) NOT NULL,
    schema_version character varying(64) DEFAULT 'corbie/mail/v1'::character varying NOT NULL,
    status character varying(16) DEFAULT 'draft'::character varying NOT NULL,
    dependencies jsonb DEFAULT '{"names": {}}'::jsonb NOT NULL,
    validation jsonb DEFAULT '[]'::jsonb NOT NULL,
    created_by character varying(255) DEFAULT ''::character varying NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    published_by character varying(255),
    published_at timestamp with time zone,
    CONSTRAINT listener_scripts_published_compiled CHECK ((((status)::text = 'draft'::text) OR (bytecode IS NOT NULL))),
    CONSTRAINT listener_scripts_revision_check CHECK ((revision > 0)),
    CONSTRAINT listener_scripts_source_size CHECK ((octet_length(source) <= 131072)),
    CONSTRAINT listener_scripts_status_check CHECK (((status)::text = ANY ((ARRAY['draft'::character varying, 'published'::character varying, 'superseded'::character varying])::text[])))
);
ALTER TABLE ONLY listener_scripts
    ADD CONSTRAINT listener_scripts_pkey PRIMARY KEY (id);
ALTER TABLE ONLY listener_scripts
    ADD CONSTRAINT listener_scripts_revision_unique UNIQUE (listener_id, revision);
CREATE INDEX listener_scripts_listener_created ON listener_scripts USING btree (listener_id, revision DESC);
CREATE UNIQUE INDEX listener_scripts_one_published ON listener_scripts USING btree (listener_id) WHERE ((status)::text = 'published'::text);
ALTER TABLE ONLY listener_scripts
    ADD CONSTRAINT listener_scripts_listener_id_fkey FOREIGN KEY (listener_id) REFERENCES listeners(id) ON DELETE CASCADE;
ALTER TABLE ONLY listener_scripts
    ADD CONSTRAINT listener_scripts_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- listener_script_dependencies
CREATE TABLE listener_script_dependencies (
    listener_id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    kind character varying(16) NOT NULL,
    ref character varying(100) NOT NULL,
    CONSTRAINT listener_script_dependencies_kind_check CHECK (((kind)::text = ANY ((ARRAY['forward'::character varying, 'relay'::character varying, 'storage'::character varying, 'endpoint'::character varying, 'template'::character varying, 'pool'::character varying, 'sets'::character varying])::text[])))
);
ALTER TABLE ONLY listener_script_dependencies
    ADD CONSTRAINT listener_script_dependencies_pkey PRIMARY KEY (listener_id, kind, ref);
CREATE INDEX listener_script_dependencies_resource ON listener_script_dependencies USING btree (tenant_id, kind, ref);
ALTER TABLE ONLY listener_script_dependencies
    ADD CONSTRAINT listener_script_dependencies_listener_id_fkey FOREIGN KEY (listener_id) REFERENCES listeners(id) ON DELETE CASCADE;
ALTER TABLE ONLY listener_script_dependencies
    ADD CONSTRAINT listener_script_dependencies_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- inbound_routes
CREATE TABLE inbound_routes (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    mta_listener_id uuid NOT NULL,
    domain_name character varying(255) NOT NULL,
    is_verified boolean DEFAULT false,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    domain_id uuid NOT NULL,
    inbound_verification_token character varying(100) NOT NULL,
    inbound_txt_verified boolean DEFAULT false NOT NULL,
    inbound_mx_verified boolean DEFAULT false NOT NULL,
    inbound_dns_last_checked_at timestamp with time zone,
    inbound_verification_status character varying(50) DEFAULT 'pending'::character varying NOT NULL,
    CONSTRAINT inbound_routes_inbound_verification_status_check CHECK (((inbound_verification_status)::text = ANY ((ARRAY['pending'::character varying, 'verified'::character varying, 'suspended'::character varying])::text[])))
);
ALTER TABLE ONLY inbound_routes
    ADD CONSTRAINT inbound_routes_domain_name_key UNIQUE (domain_name);
ALTER TABLE ONLY inbound_routes
    ADD CONSTRAINT inbound_routes_inbound_verification_token_unique UNIQUE (inbound_verification_token);
ALTER TABLE ONLY inbound_routes
    ADD CONSTRAINT inbound_routes_pkey PRIMARY KEY (id);
CREATE INDEX idx_inbound_routes_domain ON inbound_routes USING btree (domain_name);
CREATE INDEX idx_inbound_routes_resource_search_trgm ON inbound_routes USING gin (lower((((((((id)::text || ' '::text) || (domain_name)::text) || ' '::text) || (domain_name)::text) || ' '::text) ||
CASE
    WHEN is_verified THEN 'Verified inbound route'::text
    ELSE 'Unverified inbound route'::text
END)) gin_trgm_ops);
CREATE INDEX idx_inbound_routes_search_trgm ON inbound_routes USING gin (lower((domain_name)::text) gin_trgm_ops);
CREATE INDEX inbound_routes_inbound_verification_status_idx ON inbound_routes USING btree (inbound_verification_status, id);
ALTER TABLE ONLY inbound_routes
    ADD CONSTRAINT inbound_routes_tenant_domain_id_fk FOREIGN KEY (tenant_id, domain_id) REFERENCES domains(tenant_id, id) ON DELETE CASCADE;
ALTER TABLE ONLY inbound_routes
    ADD CONSTRAINT inbound_routes_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;
ALTER TABLE ONLY inbound_routes
    ADD CONSTRAINT inbound_routes_tenant_listener_fk FOREIGN KEY (tenant_id, mta_listener_id) REFERENCES listeners(tenant_id, id) ON DELETE CASCADE;

-- submission_listener_domain_grants
CREATE TABLE submission_listener_domain_grants (
    tenant_id uuid NOT NULL,
    listener_id uuid NOT NULL,
    domain_id uuid NOT NULL,
    subdomain_scope character varying(32) DEFAULT 'exact'::character varying NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT submission_listener_domain_grants_subdomain_scope_check CHECK (((subdomain_scope)::text = ANY ((ARRAY['exact'::character varying, 'include_subdomains'::character varying])::text[])))
);
ALTER TABLE ONLY submission_listener_domain_grants
    ADD CONSTRAINT submission_listener_domain_grants_pkey PRIMARY KEY (listener_id, domain_id);
CREATE INDEX idx_submission_listener_domain_grants_domain ON submission_listener_domain_grants USING btree (domain_id, listener_id);
CREATE INDEX idx_submission_listener_domain_grants_tenant ON submission_listener_domain_grants USING btree (tenant_id);
ALTER TABLE ONLY submission_listener_domain_grants
    ADD CONSTRAINT submission_listener_domain_grants_tenant_domain_fk FOREIGN KEY (tenant_id, domain_id) REFERENCES domains(tenant_id, id) ON DELETE CASCADE;
ALTER TABLE ONLY submission_listener_domain_grants
    ADD CONSTRAINT submission_listener_domain_grants_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;
ALTER TABLE ONLY submission_listener_domain_grants
    ADD CONSTRAINT submission_listener_domain_grants_tenant_listener_fk FOREIGN KEY (tenant_id, listener_id) REFERENCES listeners(tenant_id, id) ON DELETE CASCADE;

-- listener_credentials
CREATE TABLE listener_credentials (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid NOT NULL,
    username character varying(20) NOT NULL,
    secret_hash character varying(255) NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP
);
ALTER TABLE ONLY listener_credentials
    ADD CONSTRAINT listener_credentials_username_key UNIQUE (username);
ALTER TABLE ONLY listener_credentials
    ADD CONSTRAINT listener_credentials_pkey PRIMARY KEY (id);
CREATE INDEX idx_listener_credentials_username ON listener_credentials USING btree (username);
CREATE INDEX idx_listener_credentials_resource_search_trgm ON listener_credentials USING gin (lower((((((((id)::text || ' '::text) || (username)::text) || ' '::text) || (username)::text) || ' '::text) || 'Listener credential'::text)) gin_trgm_ops);
ALTER TABLE ONLY listener_credentials
    ADD CONSTRAINT listener_credentials_listener_id_fkey FOREIGN KEY (listener_id) REFERENCES listeners(id) ON DELETE CASCADE;
ALTER TABLE ONLY listener_credentials
    ADD CONSTRAINT listener_credentials_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- feedback_signals
CREATE TABLE feedback_signals (
    signal_id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid,
    recipient character varying(255) NOT NULL,
    normalized_recipient character varying(255) NOT NULL,
    signal_type character varying(50) NOT NULL,
    source character varying(50) NOT NULL,
    message_ref text,
    task_id uuid,
    stream_type character varying(50),
    smtp_status_code integer,
    enhanced_status_code character varying(32),
    diagnostic_text text,
    occurred_at timestamp with time zone NOT NULL,
    inserted_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT feedback_signals_signal_type_check CHECK (((signal_type)::text = ANY ((ARRAY['hard_bounce'::character varying, 'spam_complaint'::character varying, 'policy_violation'::character varying, 'one_click_unsubscribe'::character varying, 'list_unsubscribe'::character varying])::text[])))
);
ALTER TABLE ONLY feedback_signals
    ADD CONSTRAINT feedback_signals_pkey PRIMARY KEY (signal_id);
CREATE INDEX idx_feedback_signals_recipient_time ON feedback_signals USING btree (normalized_recipient, occurred_at DESC);
CREATE INDEX idx_feedback_signals_tenant_time ON feedback_signals USING btree (tenant_id, occurred_at DESC);
ALTER TABLE ONLY feedback_signals
    ADD CONSTRAINT feedback_signals_listener_id_fkey FOREIGN KEY (listener_id) REFERENCES listeners(id) ON DELETE SET NULL;
ALTER TABLE ONLY feedback_signals
    ADD CONSTRAINT feedback_signals_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- feedback_delivery_refs
CREATE TABLE feedback_delivery_refs (
    token_hash bytea NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid,
    recipient character varying(255) NOT NULL,
    normalized_recipient character varying(255) NOT NULL,
    stream_type character varying(50),
    message_ref text,
    task_id uuid,
    mail_from character varying(255) NOT NULL,
    bounce_address character varying(255) NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    expires_at timestamp with time zone NOT NULL
);
ALTER TABLE ONLY feedback_delivery_refs
    ADD CONSTRAINT feedback_delivery_refs_pkey PRIMARY KEY (token_hash);
CREATE INDEX idx_feedback_delivery_refs_expires_at ON feedback_delivery_refs USING btree (expires_at);
CREATE INDEX idx_feedback_delivery_refs_task_id ON feedback_delivery_refs USING btree (task_id) WHERE (task_id IS NOT NULL);
ALTER TABLE ONLY feedback_delivery_refs
    ADD CONSTRAINT feedback_delivery_refs_listener_id_fkey FOREIGN KEY (listener_id) REFERENCES listeners(id) ON DELETE SET NULL;
ALTER TABLE ONLY feedback_delivery_refs
    ADD CONSTRAINT feedback_delivery_refs_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- feedback_learning_events
CREATE TABLE feedback_learning_events (
    event_id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid,
    disposition character varying(16) NOT NULL,
    status character varying(16) NOT NULL,
    matched_hash_kind character varying(64) NOT NULL,
    matched_hash bytea NOT NULL,
    source_event_id uuid,
    message_ref text,
    task_id uuid,
    direction character varying(64),
    stream_type character varying(64),
    error_text text,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    completed_at timestamp with time zone,
    CONSTRAINT feedback_learning_events_disposition_check CHECK (((disposition)::text = ANY ((ARRAY['spam'::character varying, 'ham'::character varying])::text[]))),
    CONSTRAINT feedback_learning_events_status_check CHECK (((status)::text = ANY ((ARRAY['accepted'::character varying, 'learned'::character varying, 'failed'::character varying])::text[])))
);
ALTER TABLE ONLY feedback_learning_events
    ADD CONSTRAINT feedback_learning_events_pkey PRIMARY KEY (event_id);
CREATE INDEX idx_feedback_learning_events_source_event ON feedback_learning_events USING btree (source_event_id) WHERE (source_event_id IS NOT NULL);
CREATE INDEX idx_feedback_learning_events_tenant_time ON feedback_learning_events USING btree (tenant_id, created_at DESC);
ALTER TABLE ONLY feedback_learning_events
    ADD CONSTRAINT feedback_learning_events_listener_id_fkey FOREIGN KEY (listener_id) REFERENCES listeners(id) ON DELETE SET NULL;
ALTER TABLE ONLY feedback_learning_events
    ADD CONSTRAINT feedback_learning_events_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- forwarding_srs_refs
CREATE TABLE forwarding_srs_refs (
    token_hash bytea NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid NOT NULL,
    task_id uuid NOT NULL,
    stream_type character varying(50) NOT NULL,
    original_mail_from character varying(255) NOT NULL,
    srs_address character varying(255) NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    forward_recipient character varying(255) DEFAULT ''::character varying NOT NULL,
    external_dsn_allowed boolean DEFAULT false NOT NULL,
    dsn_auth_method character varying(64) DEFAULT ''::character varying NOT NULL,
    message_ref text DEFAULT ''::text NOT NULL
);
ALTER TABLE ONLY forwarding_srs_refs
    ADD CONSTRAINT forwarding_srs_refs_pkey PRIMARY KEY (token_hash);
CREATE UNIQUE INDEX idx_forwarding_srs_refs_address ON forwarding_srs_refs USING btree (lower((srs_address)::text));
CREATE INDEX idx_forwarding_srs_refs_expires_at ON forwarding_srs_refs USING btree (expires_at);
ALTER TABLE ONLY forwarding_srs_refs
    ADD CONSTRAINT forwarding_srs_refs_listener_tenant_fk FOREIGN KEY (tenant_id, listener_id) REFERENCES listeners(tenant_id, id) ON DELETE CASCADE;
ALTER TABLE ONLY forwarding_srs_refs
    ADD CONSTRAINT forwarding_srs_refs_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- mta_recipient_outcomes
CREATE TABLE mta_recipient_outcomes (
    id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid NOT NULL,
    message_ref text NOT NULL,
    recipient_ordinal integer NOT NULL,
    recipient_domain character varying(255) NOT NULL,
    used_listener_default boolean DEFAULT false NOT NULL,
    terminal_action character varying(32) NOT NULL,
    disposition character varying(32) NOT NULL,
    smtp_status_code integer DEFAULT 0 NOT NULL,
    enhanced_status_code character varying(32) DEFAULT ''::character varying NOT NULL,
    audit_reason text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    script_revision_id uuid,
    CONSTRAINT mta_recipient_outcomes_action_check CHECK (((terminal_action)::text = 'REJECT'::text)),
    CONSTRAINT mta_recipient_outcomes_disposition_check CHECK (((disposition)::text = ANY ((ARRAY['smtp_rejected'::character varying, 'mixed_suppressed'::character varying])::text[]))),
    CONSTRAINT mta_recipient_outcomes_ordinal_check CHECK ((recipient_ordinal >= 0)),
    CONSTRAINT mta_recipient_outcomes_smtp_status_check CHECK (((smtp_status_code >= 400) AND (smtp_status_code <= 599)))
);
ALTER TABLE ONLY mta_recipient_outcomes
    ADD CONSTRAINT mta_recipient_outcomes_pkey PRIMARY KEY (id);
CREATE INDEX idx_mta_recipient_outcomes_tenant_created ON mta_recipient_outcomes USING btree (tenant_id, created_at DESC, id DESC);
ALTER TABLE ONLY mta_recipient_outcomes
    ADD CONSTRAINT mta_recipient_outcomes_listener_tenant_fk FOREIGN KEY (tenant_id, listener_id) REFERENCES listeners(tenant_id, id) ON DELETE CASCADE;
ALTER TABLE ONLY mta_recipient_outcomes
    ADD CONSTRAINT mta_recipient_outcomes_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- smtp_generated_task_outbox
CREATE TABLE smtp_generated_task_outbox (
    id uuid NOT NULL,
    owner_service character varying(32) NOT NULL,
    kind character varying(32) NOT NULL,
    dedupe_key bytea NOT NULL,
    task_id uuid NOT NULL,
    source_task_id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid NOT NULL,
    subject text NOT NULL,
    task_payload bytea NOT NULL,
    ledger_event_payload bytea,
    status character varying(20) DEFAULT 'pending'::character varying NOT NULL,
    attempt_count integer DEFAULT 0 NOT NULL,
    available_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    locked_at timestamp with time zone,
    published_at timestamp with time zone,
    last_error text,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT smtp_generated_task_outbox_attempt_count_check CHECK ((attempt_count >= 0)),
    CONSTRAINT smtp_generated_task_outbox_kind_check CHECK (((kind)::text = ANY ((ARRAY['srs_return'::character varying, 'local_dsn'::character varying])::text[]))),
    CONSTRAINT smtp_generated_task_outbox_owner_check CHECK (((owner_service)::text = ANY ((ARRAY['smtp-mta'::character varying, 'smtp-egress'::character varying])::text[]))),
    CONSTRAINT smtp_generated_task_outbox_status_check CHECK (((status)::text = ANY ((ARRAY['pending'::character varying, 'publishing'::character varying, 'published'::character varying, 'dead_letter'::character varying])::text[])))
);
ALTER TABLE ONLY smtp_generated_task_outbox
    ADD CONSTRAINT smtp_generated_task_outbox_owner_service_kind_dedupe_key_key UNIQUE (owner_service, kind, dedupe_key);
ALTER TABLE ONLY smtp_generated_task_outbox
    ADD CONSTRAINT smtp_generated_task_outbox_pkey PRIMARY KEY (id);
ALTER TABLE ONLY smtp_generated_task_outbox
    ADD CONSTRAINT smtp_generated_task_outbox_task_id_key UNIQUE (task_id);
CREATE INDEX idx_smtp_generated_task_outbox_claim ON smtp_generated_task_outbox USING btree (owner_service, available_at, created_at) WHERE ((status)::text = ANY ((ARRAY['pending'::character varying, 'publishing'::character varying])::text[]));
CREATE INDEX idx_smtp_generated_task_outbox_cleanup ON smtp_generated_task_outbox USING btree (updated_at) WHERE ((status)::text = 'published'::text);
ALTER TABLE ONLY smtp_generated_task_outbox
    ADD CONSTRAINT smtp_generated_task_outbox_listener_tenant_fk FOREIGN KEY (tenant_id, listener_id) REFERENCES listeners(tenant_id, id) ON DELETE CASCADE;
ALTER TABLE ONLY smtp_generated_task_outbox
    ADD CONSTRAINT smtp_generated_task_outbox_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- listener_mta_rate_limit_overrides
CREATE TABLE listener_mta_rate_limit_overrides (
    listener_id uuid NOT NULL,
    tenant_id uuid NOT NULL,
    message_rate_per_minute double precision CONSTRAINT listener_mta_rate_limit_overri_message_rate_per_minute_not_null NOT NULL,
    recipient_rate_per_minute double precision CONSTRAINT listener_mta_rate_limit_over_recipient_rate_per_minute_not_null NOT NULL,
    task_rate_per_minute double precision NOT NULL,
    burst integer NOT NULL,
    max_concurrency integer NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT listener_mta_rate_limit_overrid_recipient_rate_per_minute_check CHECK ((recipient_rate_per_minute > (0)::double precision)),
    CONSTRAINT listener_mta_rate_limit_overrides_burst_check CHECK ((burst > 0)),
    CONSTRAINT listener_mta_rate_limit_overrides_max_concurrency_check CHECK ((max_concurrency > 0)),
    CONSTRAINT listener_mta_rate_limit_overrides_message_rate_per_minute_check CHECK ((message_rate_per_minute > (0)::double precision)),
    CONSTRAINT listener_mta_rate_limit_overrides_task_rate_per_minute_check CHECK ((task_rate_per_minute > (0)::double precision))
);
ALTER TABLE ONLY listener_mta_rate_limit_overrides
    ADD CONSTRAINT listener_mta_rate_limit_overrides_pkey PRIMARY KEY (listener_id);
CREATE INDEX idx_listener_mta_rate_limit_overrides_tenant ON listener_mta_rate_limit_overrides USING btree (tenant_id);
ALTER TABLE ONLY listener_mta_rate_limit_overrides
    ADD CONSTRAINT listener_mta_rate_limit_override_tenant_listener_fk FOREIGN KEY (tenant_id, listener_id) REFERENCES listeners(tenant_id, id) ON DELETE CASCADE;
ALTER TABLE ONLY listener_mta_rate_limit_overrides
    ADD CONSTRAINT listener_mta_rate_limit_overrides_listener_id_fkey FOREIGN KEY (listener_id) REFERENCES listeners(id) ON DELETE CASCADE;
ALTER TABLE ONLY listener_mta_rate_limit_overrides
    ADD CONSTRAINT listener_mta_rate_limit_overrides_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- tenant_reputation_events
CREATE TABLE tenant_reputation_events (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid,
    source_event_id uuid NOT NULL,
    source_type character varying(50) NOT NULL,
    signal_type character varying(50),
    delta integer DEFAULT 0 NOT NULL,
    score_before integer,
    score_after integer,
    occurred_at timestamp with time zone NOT NULL,
    inserted_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT tenant_reputation_events_score_after_check CHECK (((score_after >= 0) AND (score_after <= 100))),
    CONSTRAINT tenant_reputation_events_score_before_check CHECK (((score_before >= 0) AND (score_before <= 100))),
    CONSTRAINT tenant_reputation_events_source_type_check CHECK (((source_type)::text = 'feedback_signal'::text))
);
ALTER TABLE ONLY tenant_reputation_events
    ADD CONSTRAINT tenant_reputation_events_pkey PRIMARY KEY (id);
ALTER TABLE ONLY tenant_reputation_events
    ADD CONSTRAINT tenant_reputation_events_source_event_id_key UNIQUE (source_event_id);
CREATE INDEX idx_tenant_reputation_events_tenant_time ON tenant_reputation_events USING btree (tenant_id, occurred_at DESC);
ALTER TABLE ONLY tenant_reputation_events
    ADD CONSTRAINT tenant_reputation_events_listener_id_fkey FOREIGN KEY (listener_id) REFERENCES listeners(id) ON DELETE SET NULL;
ALTER TABLE ONLY tenant_reputation_events
    ADD CONSTRAINT tenant_reputation_events_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- forwarding_srs_return_receipts
CREATE TABLE forwarding_srs_return_receipts (
    token_hash bytea NOT NULL,
    message_fingerprint bytea NOT NULL,
    tenant_id uuid NOT NULL,
    listener_id uuid NOT NULL,
    forward_task_id uuid NOT NULL,
    outbox_id uuid,
    disposition character varying(32) NOT NULL,
    smtp_status_code integer DEFAULT 0 NOT NULL,
    enhanced_status_code character varying(32) DEFAULT ''::character varying NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT forwarding_srs_return_receipts_disposition_check CHECK (((disposition)::text = ANY ((ARRAY['relayed'::character varying, 'unauthenticated'::character varying, 'malformed'::character varying, 'unmatched'::character varying])::text[])))
);
ALTER TABLE ONLY forwarding_srs_return_receipts
    ADD CONSTRAINT forwarding_srs_return_receipts_pkey PRIMARY KEY (token_hash, message_fingerprint);
CREATE INDEX idx_forwarding_srs_return_receipts_task ON forwarding_srs_return_receipts USING btree (forward_task_id, created_at DESC);
ALTER TABLE ONLY forwarding_srs_return_receipts
    ADD CONSTRAINT forwarding_srs_return_receipts_listener_tenant_fk FOREIGN KEY (tenant_id, listener_id) REFERENCES listeners(tenant_id, id) ON DELETE CASCADE;
ALTER TABLE ONLY forwarding_srs_return_receipts
    ADD CONSTRAINT forwarding_srs_return_receipts_outbox_id_fkey FOREIGN KEY (outbox_id) REFERENCES smtp_generated_task_outbox(id) ON DELETE SET NULL;
ALTER TABLE ONLY forwarding_srs_return_receipts
    ADD CONSTRAINT forwarding_srs_return_receipts_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;
ALTER TABLE ONLY forwarding_srs_return_receipts
    ADD CONSTRAINT forwarding_srs_return_receipts_token_hash_fkey FOREIGN KEY (token_hash) REFERENCES forwarding_srs_refs(token_hash) ON DELETE CASCADE;

-- Foreign keys between tables that reference each other.
ALTER TABLE ONLY listeners
    ADD CONSTRAINT listeners_active_script_revision_id_fkey FOREIGN KEY (active_script_revision_id) REFERENCES listener_scripts(id) ON DELETE SET NULL;

-- The IP inventory's references to its agent and warmup schedule. Removing an agent leaves its IPs
-- in place, without an agent, for an operator to drain; a schedule in use cannot be removed.
ALTER TABLE ONLY ip_addresses
    ADD CONSTRAINT ip_addresses_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES edge_agents(id) ON DELETE SET NULL;
ALTER TABLE ONLY ip_addresses
    ADD CONSTRAINT ip_addresses_warmup_schedule_id_fkey FOREIGN KEY (warmup_schedule_id) REFERENCES warmup_schedules(id) ON DELETE RESTRICT;
CREATE INDEX ip_addresses_agent_id_idx ON ip_addresses USING btree (agent_id);

-- tenant_holds: any number of actors can hold a workspace; each releases only its own hold, named by
-- the opaque owner token it chose. The effective state is derived at read: a workspace is held for
-- a scope while any row for that scope exists. Core never interprets the reason
-- (core/ARCHITECTURE.md, extension point 3; boundary log 12 and 13).
CREATE TABLE tenant_holds (
    tenant_id uuid NOT NULL,
    scope character varying(16) NOT NULL,
    owner character varying(100) NOT NULL,
    reason text NOT NULL,
    set_by text NOT NULL,
    set_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT tenant_holds_scope_check CHECK (((scope)::text = ANY ((ARRAY['access'::character varying, 'outbound'::character varying])::text[]))),
    CONSTRAINT tenant_holds_owner_check CHECK (((owner)::text ~ '^[a-z0-9][a-z0-9._:-]*$'::text)),
    CONSTRAINT tenant_holds_reason_check CHECK ((btrim(reason) <> ''::text)),
    CONSTRAINT tenant_holds_set_by_check CHECK ((btrim(set_by) <> ''::text))
);
ALTER TABLE ONLY tenant_holds
    ADD CONSTRAINT tenant_holds_pkey PRIMARY KEY (tenant_id, scope, owner);
ALTER TABLE ONLY tenant_holds
    ADD CONSTRAINT tenant_holds_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- tenant_hold_events: the history of holds set and released.
CREATE TABLE tenant_hold_events (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    scope character varying(16) NOT NULL,
    owner character varying(100) NOT NULL,
    action character varying(16) NOT NULL,
    reason text,
    actor text NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT tenant_hold_events_scope_check CHECK (((scope)::text = ANY ((ARRAY['access'::character varying, 'outbound'::character varying])::text[]))),
    CONSTRAINT tenant_hold_events_action_check CHECK (((action)::text = ANY ((ARRAY['set'::character varying, 'released'::character varying])::text[])))
);
ALTER TABLE ONLY tenant_hold_events
    ADD CONSTRAINT tenant_hold_events_pkey PRIMARY KEY (id);
CREATE INDEX idx_tenant_hold_events_tenant_created ON tenant_hold_events USING btree (tenant_id, created_at DESC, id DESC);
ALTER TABLE ONLY tenant_hold_events
    ADD CONSTRAINT tenant_hold_events_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- tenant_features: per-workspace feature settings, one row per feature that differs from off. A
-- feature is a name in the CHECK below and a constant in code; cloud sets them from plans
-- (boundary log 2). inbound_spam_scan turns on Rspamd scanning of inbound mail.
CREATE TABLE tenant_features (
    tenant_id uuid NOT NULL,
    feature character varying(64) NOT NULL,
    enabled boolean NOT NULL,
    updated_by text NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT tenant_features_feature_check CHECK (((feature)::text = ANY ((ARRAY['inbound_spam_scan'::character varying])::text[])))
);
ALTER TABLE ONLY tenant_features
    ADD CONSTRAINT tenant_features_pkey PRIMARY KEY (tenant_id, feature);
ALTER TABLE ONLY tenant_features
    ADD CONSTRAINT tenant_features_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;

-- Identity (docs/design/identity.md). Corbie holds no credential: a user is keyed by provider
-- identities, and every token is stored only as its SHA-256 hash.

-- users: one row per person. is_platform_admin is set only by an audited operator command.
CREATE TABLE users (
    id uuid DEFAULT uuidv7() NOT NULL,
    display_name text DEFAULT ''::text NOT NULL,
    email text,
    is_platform_admin boolean DEFAULT false NOT NULL,
    status character varying(32) DEFAULT 'active'::character varying NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT users_status_check CHECK (((status)::text = ANY ((ARRAY['active'::character varying, 'disabled'::character varying])::text[])))
);
ALTER TABLE ONLY users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);

-- user_identities: a user's sign-in identities. Identity is (issuer, subject), never the email.
CREATE TABLE user_identities (
    id uuid DEFAULT uuidv7() NOT NULL,
    user_id uuid NOT NULL,
    issuer text NOT NULL,
    subject text NOT NULL,
    provider_kind character varying(16) NOT NULL,
    email text,
    email_verified boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    last_seen_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT user_identities_provider_kind_check CHECK (((provider_kind)::text = ANY ((ARRAY['oidc'::character varying, 'github'::character varying])::text[]))),
    CONSTRAINT user_identities_issuer_check CHECK ((btrim(issuer) <> ''::text)),
    CONSTRAINT user_identities_subject_check CHECK ((btrim(subject) <> ''::text))
);
ALTER TABLE ONLY user_identities
    ADD CONSTRAINT user_identities_pkey PRIMARY KEY (id);
ALTER TABLE ONLY user_identities
    ADD CONSTRAINT user_identities_issuer_subject_key UNIQUE (issuer, subject);
CREATE INDEX idx_user_identities_user ON user_identities USING btree (user_id);
ALTER TABLE ONLY user_identities
    ADD CONSTRAINT user_identities_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

-- workspace_members: a user's role in one workspace. Every workspace keeps at least one owner; the
-- code that removes a member or changes a role locks the tenants row and counts owners in the same
-- transaction. What each role may do is settled with the API (T20).
CREATE TABLE workspace_members (
    tenant_id uuid NOT NULL,
    user_id uuid NOT NULL,
    role character varying(32) NOT NULL,
    invited_by uuid,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT workspace_members_role_check CHECK (((role)::text = ANY ((ARRAY['owner'::character varying, 'admin'::character varying, 'operator'::character varying])::text[])))
);
ALTER TABLE ONLY workspace_members
    ADD CONSTRAINT workspace_members_pkey PRIMARY KEY (tenant_id, user_id);
CREATE INDEX idx_workspace_members_user ON workspace_members USING btree (user_id);
ALTER TABLE ONLY workspace_members
    ADD CONSTRAINT workspace_members_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;
ALTER TABLE ONLY workspace_members
    ADD CONSTRAINT workspace_members_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE ONLY workspace_members
    ADD CONSTRAINT workspace_members_invited_by_fkey FOREIGN KEY (invited_by) REFERENCES users(id) ON DELETE SET NULL;

-- workspace_invites: a single-use, expiring invitation sent through systemmail.
CREATE TABLE workspace_invites (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    role character varying(32) NOT NULL,
    email text NOT NULL,
    token_hash bytea NOT NULL,
    status character varying(32) DEFAULT 'pending'::character varying NOT NULL,
    invited_by uuid,
    accepted_by uuid,
    accepted_identity_id uuid,
    expires_at timestamp with time zone NOT NULL,
    accepted_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT workspace_invites_role_check CHECK (((role)::text = ANY ((ARRAY['owner'::character varying, 'admin'::character varying, 'operator'::character varying])::text[]))),
    CONSTRAINT workspace_invites_status_check CHECK (((status)::text = ANY ((ARRAY['pending'::character varying, 'accepted'::character varying, 'revoked'::character varying])::text[]))),
    CONSTRAINT workspace_invites_accepted_check CHECK (((((status)::text = 'accepted'::text) = (accepted_at IS NOT NULL)) AND ((accepted_at IS NULL) OR (accepted_by IS NOT NULL))))
);
ALTER TABLE ONLY workspace_invites
    ADD CONSTRAINT workspace_invites_pkey PRIMARY KEY (id);
ALTER TABLE ONLY workspace_invites
    ADD CONSTRAINT workspace_invites_token_hash_key UNIQUE (token_hash);
CREATE INDEX idx_workspace_invites_tenant ON workspace_invites USING btree (tenant_id, created_at DESC);
ALTER TABLE ONLY workspace_invites
    ADD CONSTRAINT workspace_invites_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;
ALTER TABLE ONLY workspace_invites
    ADD CONSTRAINT workspace_invites_invited_by_fkey FOREIGN KEY (invited_by) REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE ONLY workspace_invites
    ADD CONSTRAINT workspace_invites_accepted_by_fkey FOREIGN KEY (accepted_by) REFERENCES users(id) ON DELETE SET NULL;
ALTER TABLE ONLY workspace_invites
    ADD CONSTRAINT workspace_invites_accepted_identity_id_fkey FOREIGN KEY (accepted_identity_id) REFERENCES user_identities(id) ON DELETE SET NULL;

-- auth_sessions: a signed-in session, with an absolute expiry and an idle timeout measured from
-- last_seen_at. Revocation takes effect on the next request.
CREATE TABLE auth_sessions (
    id uuid DEFAULT uuidv7() NOT NULL,
    token_hash bytea NOT NULL,
    user_id uuid NOT NULL,
    identity_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    last_seen_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    CONSTRAINT auth_sessions_expiry_check CHECK ((expires_at > created_at))
);
ALTER TABLE ONLY auth_sessions
    ADD CONSTRAINT auth_sessions_pkey PRIMARY KEY (id);
ALTER TABLE ONLY auth_sessions
    ADD CONSTRAINT auth_sessions_token_hash_key UNIQUE (token_hash);
CREATE INDEX idx_auth_sessions_user ON auth_sessions USING btree (user_id);
ALTER TABLE ONLY auth_sessions
    ADD CONSTRAINT auth_sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;
ALTER TABLE ONLY auth_sessions
    ADD CONSTRAINT auth_sessions_identity_id_fkey FOREIGN KEY (identity_id) REFERENCES user_identities(id) ON DELETE CASCADE;

-- api_tokens: workspace API tokens. A token belongs to the workspace, not to the member who created
-- it, so it outlives that member.
CREATE TABLE api_tokens (
    id uuid DEFAULT uuidv7() NOT NULL,
    tenant_id uuid NOT NULL,
    name character varying(100) NOT NULL,
    token_hash bytea NOT NULL,
    scopes text[] NOT NULL,
    created_by uuid,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    expires_at timestamp with time zone,
    last_used_at timestamp with time zone,
    revoked_at timestamp with time zone,
    CONSTRAINT api_tokens_scopes_check CHECK ((cardinality(scopes) > 0)),
    CONSTRAINT api_tokens_name_check CHECK ((btrim((name)::text) <> ''::text))
);
ALTER TABLE ONLY api_tokens
    ADD CONSTRAINT api_tokens_pkey PRIMARY KEY (id);
ALTER TABLE ONLY api_tokens
    ADD CONSTRAINT api_tokens_token_hash_key UNIQUE (token_hash);
CREATE INDEX idx_api_tokens_tenant ON api_tokens USING btree (tenant_id, created_at DESC);
ALTER TABLE ONLY api_tokens
    ADD CONSTRAINT api_tokens_tenant_id_fkey FOREIGN KEY (tenant_id) REFERENCES tenants(id) ON DELETE CASCADE;
ALTER TABLE ONLY api_tokens
    ADD CONSTRAINT api_tokens_created_by_fkey FOREIGN KEY (created_by) REFERENCES users(id) ON DELETE SET NULL;

-- Functions for the triggers below, created after the tables because some declare a
-- table's row type.

-- +goose StatementBegin
CREATE FUNCTION assign_default_limit_profile_to_tenant() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    INSERT INTO tenant_limit_profiles (tenant_id, profile_id)
    SELECT NEW.id, sp.id
    FROM limit_profiles sp
    WHERE sp.is_default
    ORDER BY sp.created_at
    LIMIT 1
    ON CONFLICT (tenant_id) DO NOTHING;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION derive_inbound_route_domain() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    owned_domain domains%ROWTYPE;
BEGIN
    SELECT * INTO owned_domain
    FROM domains
    WHERE id = NEW.domain_id
      AND tenant_id = NEW.tenant_id;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'inbound route domain is not owned by tenant'
            USING ERRCODE = '23503', CONSTRAINT = 'inbound_routes_tenant_domain_id_fk';
    END IF;
    NEW.domain_name := owned_domain.domain_name;
    NEW.is_verified := NEW.inbound_verification_status = 'verified';
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION lock_mutated_tenant_resource_reference() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    resource_kind TEXT := TG_ARGV[0];
    reference_key TEXT := TG_ARGV[1];
    resource_ref TEXT;
BEGIN
    resource_ref := to_jsonb(OLD)->>reference_key;
    PERFORM lock_tenant_resource_reference(OLD.tenant_id, resource_kind, resource_ref);
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION lock_route_pool_reference(pool_id uuid) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(hashtextextended(pool_id::text, 0));
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION lock_tenant_resource_reference(resource_tenant_id uuid, resource_kind text, resource_ref text) RETURNS void
    LANGUAGE plpgsql
    AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(
        hashtextextended(resource_tenant_id::text || ':' || resource_kind || ':' || resource_ref, 0)
    );
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION preserve_active_ip_pool_address() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    pool_status VARCHAR(50);
BEGIN
    IF OLD.status IS DISTINCT FROM 'active'
       OR (TG_OP = 'UPDATE' AND NEW.status = 'active') THEN
        IF TG_OP = 'DELETE' THEN
            RETURN OLD;
        END IF;
        RETURN NEW;
    END IF;
    -- Serialize address removal against pool status changes and removals in the
    -- same pool. The following statement gets a fresh READ COMMITTED snapshot.
    SELECT status
    INTO pool_status
    FROM ip_pools
    WHERE id = OLD.pool_id
    FOR UPDATE;
    IF pool_status = 'active' AND NOT EXISTS (
        SELECT 1
        FROM ip_addresses
        WHERE pool_id = OLD.pool_id
          AND id <> OLD.id
          AND status = 'active'
    ) THEN
        RAISE EXCEPTION 'active ip pool must retain an active IP address'
            USING ERRCODE = '23514',
                  CONSTRAINT = 'ip_pool_active_ip_required';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION protect_listener_script_revision() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF OLD.source IS DISTINCT FROM NEW.source
       OR OLD.bytecode IS DISTINCT FROM NEW.bytecode
       OR OLD.dependencies IS DISTINCT FROM NEW.dependencies
       OR OLD.listener_id IS DISTINCT FROM NEW.listener_id
       OR OLD.revision IS DISTINCT FROM NEW.revision THEN
        RAISE EXCEPTION 'script revisions are immutable'
            USING ERRCODE = '23514', CONSTRAINT = 'listener_script_revision_immutable';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION protect_referenced_auto_reply_template() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.is_active AND NEW.from_address IS NOT DISTINCT FROM OLD.from_address THEN
        RETURN NEW;
    END IF;
    IF EXISTS (
        SELECT 1 FROM listener_script_dependencies
        WHERE tenant_id = OLD.tenant_id AND kind = 'template' AND ref = OLD.template_ref
    ) THEN
        RAISE EXCEPTION 'auto-reply template is referenced by a published routing script'
            USING ERRCODE = '23503', CONSTRAINT = 'auto_reply_template_referenced';
    END IF;
    IF TG_OP = 'DELETE' THEN
        RETURN OLD;
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION protect_referenced_dedicated_ip_pool() RETURNS trigger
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

-- +goose StatementBegin
CREATE FUNCTION protect_referenced_tenant_resource() RETURNS trigger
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
CREATE FUNCTION protect_smtp_forward_destination_reference() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    PERFORM lock_tenant_resource_reference(OLD.tenant_id, 'smtp_forward_destination', OLD.destination_ref);
    IF TG_OP = 'UPDATE'
       AND OLD.tenant_id = NEW.tenant_id
       AND OLD.destination_ref = NEW.destination_ref
       AND OLD.email_address = NEW.email_address THEN
        IF OLD.verification_status = 'verified' AND NEW.verification_status <> 'verified' THEN
            RAISE EXCEPTION 'verified SMTP forward destinations cannot become unverified'
                USING ERRCODE = '23514', CONSTRAINT = 'smtp_forward_destination_verification_immutable';
        END IF;
        RETURN NEW;
    END IF;
    IF EXISTS (
        SELECT 1 FROM listener_script_dependencies
        WHERE tenant_id = OLD.tenant_id AND kind = 'forward' AND ref = OLD.destination_ref
    ) THEN
        RAISE EXCEPTION 'SMTP forward destination is referenced by a published routing script'
            USING ERRCODE = '23503', CONSTRAINT = 'smtp_forward_destination_referenced';
    END IF;
    IF TG_OP = 'UPDATE' THEN
        IF OLD.tenant_id <> NEW.tenant_id
           OR OLD.destination_ref <> NEW.destination_ref
           OR OLD.email_address <> NEW.email_address THEN
            RAISE EXCEPTION 'SMTP forward destination identity is immutable'
                USING ERRCODE = '23514', CONSTRAINT = 'smtp_forward_destination_identity_immutable';
        END IF;
        RETURN NEW;
    END IF;
    RETURN OLD;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION require_active_default_limit_profile() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM limit_profiles
        WHERE is_default
          AND is_active
    ) THEN
        RAISE EXCEPTION 'an active default limit profile is required'
            USING ERRCODE = '23514',
                  CONSTRAINT = 'limit_profile_active_default_required';
    END IF;
    RETURN NULL;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION sync_inbound_route_domain_name() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    UPDATE inbound_routes
    SET domain_name = NEW.domain_name
    WHERE domain_id = NEW.id;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION validate_inbound_route_mta_listener() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    listener_kind listeners.listener_type%TYPE;
BEGIN
    SELECT listener_type
    INTO listener_kind
    FROM listeners
    WHERE id = NEW.mta_listener_id;
    IF listener_kind IS NULL THEN
        RETURN NEW;
    END IF;
    IF listener_kind <> 'mta' THEN
        RAISE EXCEPTION 'inbound_routes.mta_listener_id must reference an mta listener'
            USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION validate_listener_active_script() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    script_listener_id UUID;
    script_status TEXT;
BEGIN
    IF NEW.active_script_revision_id IS NULL THEN
        RETURN NEW;
    END IF;
    SELECT listener_id, status INTO script_listener_id, script_status
    FROM listener_scripts
    WHERE id = NEW.active_script_revision_id;
    IF script_listener_id IS DISTINCT FROM NEW.id OR script_status IS DISTINCT FROM 'published' THEN
        RAISE EXCEPTION 'active script revision must be a published revision of this listener'
            USING ERRCODE = '23514', CONSTRAINT = 'listener_active_script_invalid';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION validate_listener_script_dependency() RETURNS trigger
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

-- +goose StatementBegin
CREATE FUNCTION validate_submission_listener_domain_grant() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
DECLARE
    listener_kind listeners.listener_type%TYPE;
BEGIN
    SELECT listener_type
    INTO listener_kind
    FROM listeners
    WHERE tenant_id = NEW.tenant_id
      AND id = NEW.listener_id;
    IF listener_kind IS NULL THEN
        RETURN NEW;
    END IF;
    IF listener_kind <> 'submission' THEN
        RAISE EXCEPTION 'submission_listener_domain_grants.listener_id must reference a submission listener'
            USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
END;
$$;
-- +goose StatementEnd

-- Triggers.
CREATE TRIGGER tenants_assign_default_limit_profile AFTER INSERT ON tenants FOR EACH ROW EXECUTE FUNCTION assign_default_limit_profile_to_tenant();
CREATE TRIGGER domains_sync_inbound_route_after_update AFTER UPDATE OF domain_name ON domains FOR EACH ROW WHEN (((old.domain_name)::text IS DISTINCT FROM (new.domain_name)::text)) EXECUTE FUNCTION sync_inbound_route_domain_name();
CREATE TRIGGER auto_reply_templates_lock_references BEFORE DELETE OR UPDATE OF from_address, is_active ON auto_reply_templates FOR EACH ROW EXECUTE FUNCTION lock_mutated_tenant_resource_reference('auto_reply_template', 'template_ref');
CREATE TRIGGER auto_reply_templates_protect_references BEFORE DELETE OR UPDATE OF from_address, is_active ON auto_reply_templates FOR EACH ROW EXECUTE FUNCTION protect_referenced_auto_reply_template();
CREATE TRIGGER smtp_forward_destinations_protect_references BEFORE DELETE OR UPDATE OF tenant_id, destination_ref, email_address, verification_status ON smtp_forward_destinations FOR EACH ROW EXECUTE FUNCTION protect_smtp_forward_destination_reference();
CREATE TRIGGER smtp_relays_lock_references BEFORE DELETE OR UPDATE OF is_active ON smtp_relays FOR EACH ROW EXECUTE FUNCTION lock_mutated_tenant_resource_reference('smtp_relay', 'relay_ref');
CREATE TRIGGER smtp_relays_protect_references BEFORE DELETE OR UPDATE OF is_active ON smtp_relays FOR EACH ROW EXECUTE FUNCTION protect_referenced_tenant_resource('relay', 'relay_ref');
CREATE TRIGGER storage_integrations_lock_references BEFORE DELETE OR UPDATE OF is_active ON storage_integrations FOR EACH ROW EXECUTE FUNCTION lock_mutated_tenant_resource_reference('storage_integration', 'storage_ref');
CREATE TRIGGER storage_integrations_protect_references BEFORE DELETE OR UPDATE OF is_active ON storage_integrations FOR EACH ROW EXECUTE FUNCTION protect_referenced_tenant_resource('storage', 'storage_ref');
CREATE TRIGGER webhook_endpoints_lock_references BEFORE DELETE OR UPDATE OF is_active ON webhook_endpoints FOR EACH ROW EXECUTE FUNCTION lock_mutated_tenant_resource_reference('webhook_endpoint', 'webhook_ref');
CREATE TRIGGER webhook_endpoints_protect_references BEFORE DELETE OR UPDATE OF is_active ON webhook_endpoints FOR EACH ROW EXECUTE FUNCTION protect_referenced_tenant_resource('endpoint', 'webhook_ref');
CREATE TRIGGER ip_pools_protect_route_pool_references BEFORE UPDATE OF status ON ip_pools FOR EACH ROW WHEN ((((old.status)::text = 'active'::text) AND ((new.status)::text <> 'active'::text))) EXECUTE FUNCTION protect_referenced_dedicated_ip_pool();
CREATE TRIGGER ip_addresses_preserve_active_pool_address BEFORE DELETE OR UPDATE OF status ON ip_addresses FOR EACH ROW EXECUTE FUNCTION preserve_active_ip_pool_address();
CREATE TRIGGER dedicated_ip_leases_protect_ref_rename BEFORE UPDATE OF ref ON dedicated_ip_leases FOR EACH ROW WHEN (((old.ref)::text IS DISTINCT FROM (new.ref)::text)) EXECUTE FUNCTION protect_referenced_dedicated_ip_pool();
CREATE TRIGGER dedicated_ip_leases_protect_route_pool_references BEFORE DELETE ON dedicated_ip_leases FOR EACH ROW EXECUTE FUNCTION protect_referenced_dedicated_ip_pool();
CREATE TRIGGER listeners_validate_active_script BEFORE INSERT OR UPDATE OF active_script_revision_id ON listeners FOR EACH ROW EXECUTE FUNCTION validate_listener_active_script();
CREATE TRIGGER listener_scripts_protect_revision BEFORE UPDATE ON listener_scripts FOR EACH ROW EXECUTE FUNCTION protect_listener_script_revision();
CREATE TRIGGER listener_script_dependencies_validate BEFORE INSERT ON listener_script_dependencies FOR EACH ROW EXECUTE FUNCTION validate_listener_script_dependency();
CREATE TRIGGER inbound_routes_derive_domain BEFORE INSERT OR UPDATE OF tenant_id, domain_id, domain_name, is_verified ON inbound_routes FOR EACH ROW EXECUTE FUNCTION derive_inbound_route_domain();
CREATE TRIGGER inbound_routes_mta_listener_guard BEFORE INSERT OR UPDATE OF mta_listener_id ON inbound_routes FOR EACH ROW EXECUTE FUNCTION validate_inbound_route_mta_listener();
CREATE TRIGGER submission_listener_domain_grants_listener_guard BEFORE INSERT OR UPDATE OF tenant_id, listener_id ON submission_listener_domain_grants FOR EACH ROW EXECUTE FUNCTION validate_submission_listener_domain_grant();
CREATE CONSTRAINT TRIGGER limit_profile_active_default_required AFTER INSERT OR DELETE OR UPDATE ON limit_profiles DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION require_active_default_limit_profile();

-- Seed data carried from mxRaven: the default limit profile, which every new tenant is assigned, and
-- the control-plane operation rate limits for every operation that stays in core. The API tasks add
-- rows for new operations.
INSERT INTO limit_profiles (profile_ref, display_name, description, is_active, is_default)
VALUES ('default', 'Default', 'Default Corbie limit profile', true, true);
INSERT INTO limit_profile_limits (profile_id)
SELECT id FROM limit_profiles WHERE profile_ref = 'default';

INSERT INTO control_plane_operation_rate_limits (operation_id, requests_per_minute, burst) VALUES
    ('addRecipientSetMember', 60, 10),
    ('batchAddRecipientSetMembers', 20, 5),
    ('batchDeleteRecipientSetMembers', 20, 5),
    ('createListenerCredential', 60, 10),
    ('createAutoReplyTemplate', 60, 10),
    ('createDomain', 20, 5),
    ('createInboundRoute', 20, 5),
    ('createListener', 20, 5),
    ('createListenerScriptRevision', 30, 10),
    ('createRecipientSet', 60, 10),
    ('createSMTPForwardDestination', 60, 10),
    ('createSMTPRelay', 20, 5),
    ('createStorageIntegration', 20, 5),
    ('createTenantSuppression', 60, 10),
    ('createWebhookEndpoint', 20, 5),
    ('deleteListenerCredential', 60, 10),
    ('deleteAutoReplyTemplate', 60, 10),
    ('deleteDomain', 60, 10),
    ('deleteInboundRoute', 60, 10),
    ('deleteListener', 60, 10),
    ('deleteListenerMTARateLimitOverride', 60, 10),
    ('deleteListenerScript', 20, 5),
    ('deleteRecipientSet', 60, 10),
    ('deleteRecipientSetMember', 60, 10),
    ('deleteSMTPForwardDestination', 60, 10),
    ('deleteSMTPRelay', 60, 10),
    ('deleteStorageIntegration', 60, 10),
    ('deleteTenantMTARateLimitOverride', 60, 10),
    ('deleteTenantSuppression', 60, 10),
    ('deleteWebhookEndpoint', 60, 10),
    ('deleteWebhookEndpointCredential', 5, 2),
    ('exportListenerScript', 60, 10),
    ('getAutoReplyTemplate', 600, 120),
    ('getAutoReplyTemplateByRef', 600, 120),
    ('getAutoReplyTemplateContent', 600, 120),
    ('getDomain', 600, 120),
    ('getInboundRoute', 600, 120),
    ('getListener', 600, 120),
    ('getListenerMTARateLimitOverride', 600, 120),
    ('getListenerNotifications', 120, 20),
    ('getListenerScript', 120, 20),
    ('getListenerScriptRevision', 120, 20),
    ('getMailAnalyticsActivityHeatmap', 60, 10),
    ('getMailAnalyticsBreakdown', 60, 10),
    ('getMailAnalyticsComparison', 60, 10),
    ('getMailAnalyticsDomainLifecycle', 60, 10),
    ('getMailAnalyticsLifecycle', 60, 10),
    ('getMailAnalyticsListenerOverview', 60, 10),
    ('getMailAnalyticsOverview', 60, 10),
    ('getMailAnalyticsSeries', 60, 10),
    ('getMailAnalyticsTaskSizeStatistics', 60, 10),
    ('getRecipientSet', 600, 120),
    ('getSMTPForwardDestination', 600, 120),
    ('getSMTPForwardDestinationByRef', 600, 120),
    ('getSMTPRelay', 600, 120),
    ('getSMTPRelayByRef', 600, 120),
    ('getSendingDomainPolicy', 600, 120),
    ('getStorageIntegration', 600, 120),
    ('getStorageIntegrationByRef', 600, 120),
    ('getTenant', 600, 120),
    ('getTenantMTARateLimitOverride', 600, 120),
    ('getTenantQuotas', 600, 120),
    ('getTenantReputation', 600, 120),
    ('getTenantSuppression', 600, 120),
    ('getWebhookEndpoint', 600, 120),
    ('getWebhookEndpointByRef', 600, 120),
    ('listListenerCredentials', 600, 120),
    ('listAuditLog', 60, 10),
    ('listAutoReplyTemplates', 600, 120),
    ('listDomainListenerGrants', 600, 120),
    ('listDomains', 600, 120),
    ('listInboundRoutes', 600, 120),
    ('listInboundRoutingOutcomes', 60, 10),
    ('listListenerScriptRevisions', 120, 20),
    ('listListeners', 600, 120),
    ('listRecipientSetMembers', 600, 120),
    ('listRecipientSets', 600, 120),
    ('listSMTPForwardDestinations', 600, 120),
    ('listSMTPRelays', 600, 120),
    ('listStorageIntegrations', 600, 120),
    ('listTenantDedicatedIPPools', 600, 120),
    ('listTenantSuppressions', 600, 120),
    ('listWebhookEndpoints', 600, 120),
    ('publishListenerScriptRevision', 20, 5),
    ('putListenerMTARateLimitOverride', 60, 10),
    ('putTenantMTARateLimitOverride', 60, 10),
    ('replaceDomain', 60, 10),
    ('replaceSendingDomainPolicy', 60, 10),
    ('rollbackListenerScript', 20, 5),
    ('rotateWebhookEndpointSecret', 5, 2),
    ('searchTenantResources', 60, 10),
    ('sendSMTPForwardDestinationVerification', 5, 2),
    ('setAutoReplyTemplateActive', 60, 10),
    ('setSMTPRelayActive', 60, 10),
    ('setStorageIntegrationActive', 60, 10),
    ('setWebhookEndpointActive', 60, 10),
    ('setWebhookEndpointCredential', 5, 2),
    ('simulateListenerScriptRevision', 60, 10),
    ('updateAutoReplyTemplate', 60, 10),
    ('updateInboundRoute', 60, 10),
    ('updateListener', 60, 10),
    ('updateListenerNotifications', 30, 5),
    ('updateListenerRspamdScanning', 60, 10),
    ('updateListenerScriptBodyAccess', 30, 5),
    ('updateRecipientSet', 60, 10),
    ('updateSMTPRelay', 20, 5),
    ('updateStorageIntegration', 20, 5),
    ('updateTenantSuppression', 60, 10),
    ('updateWebhookEndpoint', 20, 5);
