-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- trace_id is the sampled OpenTelemetry trace that published the event, as 32 hex digits, so
-- support can go from a message's ledger rows to its trace. It is empty for an unsampled trace
-- and for every event written before this column.

-- +goose NO TRANSACTION
-- +goose Up
ALTER TABLE mail_events ADD COLUMN IF NOT EXISTS trace_id String;

-- +goose Down
ALTER TABLE mail_events DROP COLUMN IF EXISTS trace_id;
