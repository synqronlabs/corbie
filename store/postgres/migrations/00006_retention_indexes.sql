-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Indexes for the daily identity-retention sweep. Each query filters on a
-- terminal timestamp, so each gets a partial index that only carries rows the
-- sweep can still consider.

-- +goose Up
CREATE INDEX idx_auth_sessions_expires ON auth_sessions (expires_at);
CREATE INDEX idx_auth_sessions_revoked ON auth_sessions (revoked_at) WHERE revoked_at IS NOT NULL;
CREATE INDEX idx_workspace_invites_expires ON workspace_invites (expires_at) WHERE status = 'pending';
CREATE INDEX idx_workspace_invites_accepted ON workspace_invites (accepted_at) WHERE status = 'accepted';
CREATE INDEX idx_workspace_invites_revoked ON workspace_invites (updated_at) WHERE status = 'revoked';
CREATE INDEX idx_api_tokens_expires ON api_tokens (expires_at) WHERE expires_at IS NOT NULL;
CREATE INDEX idx_api_tokens_revoked ON api_tokens (revoked_at) WHERE revoked_at IS NOT NULL;
CREATE INDEX idx_app_tokens_refresh_expires ON app_tokens (refresh_expires_at);

-- +goose Down
DROP INDEX idx_app_tokens_refresh_expires;
DROP INDEX idx_api_tokens_revoked;
DROP INDEX idx_api_tokens_expires;
DROP INDEX idx_workspace_invites_revoked;
DROP INDEX idx_workspace_invites_accepted;
DROP INDEX idx_workspace_invites_expires;
DROP INDEX idx_auth_sessions_revoked;
DROP INDEX idx_auth_sessions_expires;
