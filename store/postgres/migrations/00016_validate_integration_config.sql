-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Validates the configuration CHECK constraints 00015 added NOT VALID. Validation takes only a
-- SHARE UPDATE EXCLUSIVE lock, so reads and writes of the tables go on while it scans them, and
-- running it in its own migration keeps it out of 00015's transaction and its exclusive locks.

-- +goose Up
ALTER TABLE smtp_relays VALIDATE CONSTRAINT smtp_relays_config_complete;
ALTER TABLE storage_integrations VALIDATE CONSTRAINT storage_integrations_config_complete;

-- +goose Down
-- A validated constraint stays valid; 00015's down migration drops it.
SELECT 1;
