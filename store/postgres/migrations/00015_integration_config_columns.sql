-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- SMTP relays and storage integrations keep the configuration a client wrote, exactly as written,
-- so the API can return it. OpenBao keeps the connection secret, whose values are the trimmed form
-- the edge agents connect with; these columns are never read to connect. Only the lengths of the
-- password and the secret key are kept here, never the values.
--
-- The columns are NULL on rows created before this migration until the scheduler's
-- integration-config-backfill driver copies them from OpenBao; those rows carry the trimmed form,
-- because that is all OpenBao has. Each table's columns are set together or not at all.
--
-- config_vault_path is the credential reference the configuration was written with. The previous
-- image, during a rolling deployment, can move vault_path to new credentials without writing the
-- configuration, so the configuration is read back only while config_vault_path equals vault_path;
-- otherwise the API reads OpenBao and the backfill copies it again.
--
-- The CHECK constraints are added NOT VALID, so adding them does not scan the tables under an
-- exclusive lock; 00016 validates them in a transaction of its own.

-- +goose Up
ALTER TABLE smtp_relays
    ADD COLUMN host text,
    ADD COLUMN port integer,
    ADD COLUMN username text,
    ADD COLUMN password_length integer,
    ADD COLUMN config_vault_path text,
    ADD CONSTRAINT smtp_relays_config_complete CHECK (
        (host IS NULL AND port IS NULL AND username IS NULL AND password_length IS NULL
            AND config_vault_path IS NULL)
        OR (host IS NOT NULL AND port IS NOT NULL AND port BETWEEN 1 AND 65535 AND username IS NOT NULL
            AND password_length IS NOT NULL AND password_length >= 0 AND config_vault_path IS NOT NULL)
    ) NOT VALID;
CREATE INDEX idx_smtp_relays_config_stale ON smtp_relays (id)
    WHERE config_vault_path IS DISTINCT FROM vault_path;

ALTER TABLE storage_integrations
    ADD COLUMN bucket_name text,
    ADD COLUMN region text,
    ADD COLUMN endpoint_url text,
    ADD COLUMN force_path_style boolean,
    ADD COLUMN access_key text,
    ADD COLUMN secret_key_length integer,
    ADD COLUMN config_vault_path text,
    ADD CONSTRAINT storage_integrations_config_complete CHECK (
        (bucket_name IS NULL AND region IS NULL AND endpoint_url IS NULL AND force_path_style IS NULL
            AND access_key IS NULL AND secret_key_length IS NULL AND config_vault_path IS NULL)
        OR (bucket_name IS NOT NULL AND region IS NOT NULL AND endpoint_url IS NOT NULL
            AND force_path_style IS NOT NULL AND access_key IS NOT NULL
            AND secret_key_length IS NOT NULL AND secret_key_length >= 0 AND config_vault_path IS NOT NULL)
    ) NOT VALID;
CREATE INDEX idx_storage_integrations_config_stale ON storage_integrations (id)
    WHERE config_vault_path IS DISTINCT FROM vault_path;

-- +goose Down
DROP INDEX idx_storage_integrations_config_stale;
ALTER TABLE storage_integrations
    DROP CONSTRAINT storage_integrations_config_complete,
    DROP COLUMN bucket_name,
    DROP COLUMN region,
    DROP COLUMN endpoint_url,
    DROP COLUMN force_path_style,
    DROP COLUMN access_key,
    DROP COLUMN secret_key_length,
    DROP COLUMN config_vault_path;

DROP INDEX idx_smtp_relays_config_stale;
ALTER TABLE smtp_relays
    DROP CONSTRAINT smtp_relays_config_complete,
    DROP COLUMN host,
    DROP COLUMN port,
    DROP COLUMN username,
    DROP COLUMN password_length,
    DROP COLUMN config_vault_path;
