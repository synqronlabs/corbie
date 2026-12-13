-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- DKIM key rotation (core/docs/design/dkim-rotation.md; decided with the operator on 2026-12-12,
-- #80). A rotation writes a new key on the standby selector and publishes it, waits until the
-- standby verifies, then makes it the active selector; the old key stays published as the standby.
--
-- dkim_rotated_at is when the active selector last changed. An existing domain counts from this
-- migration, so its first scheduled rotation comes one interval after the release.
-- dkim_rotation_requested_at marks a rotation the scheduler or the API asked for, and
-- dkim_rotation_published_at when its new standby key was stored and published.

-- +goose Up
ALTER TABLE domains
    ADD COLUMN dkim_rotated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    ADD COLUMN dkim_rotation_requested_at timestamp with time zone,
    ADD COLUMN dkim_rotation_published_at timestamp with time zone,
    ADD CONSTRAINT domains_dkim_rotation_order_check
        CHECK (dkim_rotation_published_at IS NULL OR dkim_rotation_requested_at IS NOT NULL);

-- +goose Down
ALTER TABLE domains
    DROP CONSTRAINT domains_dkim_rotation_order_check,
    DROP COLUMN dkim_rotation_published_at,
    DROP COLUMN dkim_rotation_requested_at,
    DROP COLUMN dkim_rotated_at;
