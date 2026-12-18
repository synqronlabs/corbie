-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- traceparent is the W3C trace context of the transaction that wrote an outbox row, so the
-- dispatcher publishes the row's task inside that trace instead of a trace of its own. It is
-- empty for rows written outside a trace and for rows written before this column; adding a column
-- with a constant default rewrites no rows.

-- +goose Up
ALTER TABLE smtp_generated_task_outbox ADD COLUMN traceparent text NOT NULL DEFAULT '';

-- +goose Down
ALTER TABLE smtp_generated_task_outbox DROP COLUMN traceparent;
