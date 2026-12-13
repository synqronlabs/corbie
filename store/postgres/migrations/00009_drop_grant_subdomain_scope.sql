-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- A sending-domain grant covers exactly its domain: the include_subdomains scope is removed
-- (decided with the operator on 2026-12-12, #78). Subdomain senders under an include_subdomains
-- grant could not be DKIM-signed, so no working configuration relied on it; a subdomain sends once
-- it is onboarded and granted as its own domain. Dropping the column at once was the operator's
-- choice: pods of the previous release that read it fail until the rollout replaces them.

-- +goose Up
ALTER TABLE submission_listener_domain_grants DROP COLUMN subdomain_scope;

-- +goose Down
ALTER TABLE submission_listener_domain_grants
    ADD COLUMN subdomain_scope character varying(32) DEFAULT 'exact'::character varying NOT NULL,
    ADD CONSTRAINT submission_listener_domain_grants_subdomain_scope_check
    CHECK (subdomain_scope::text = ANY (ARRAY['exact', 'include_subdomains']::text[]));
