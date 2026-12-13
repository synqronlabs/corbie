-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- An invite's token is minted by the system mail sender when it sends the invite, and only its hash
-- is kept, on the mail job (docs/design/identity.md, "Membership"; decided with the operator on
-- 2026-11-30). The invite row holds no token. No invite exists before this migration.

-- +goose Up
ALTER TABLE workspace_invites DROP CONSTRAINT workspace_invites_token_hash_key;
ALTER TABLE workspace_invites DROP COLUMN token_hash;

-- +goose Down
ALTER TABLE workspace_invites ADD COLUMN token_hash bytea;
ALTER TABLE workspace_invites ADD CONSTRAINT workspace_invites_token_hash_key UNIQUE (token_hash);
