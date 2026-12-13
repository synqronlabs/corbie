-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Contracts 00012 (issue #125): warmup belongs to the pool, and no running image reads
-- warmup_schedules or writes ip_addresses.warmup_schedule_id or warmup_idle_through. The operator
-- approved the drop once a release containing #124 was live in production.
--
-- The down migration recreates the table and both columns empty: schedules, placements, and idle
-- marks are not restored. An image before #124 rolled back onto it finds every IP without a
-- schedule, so it sends without a warmup cap until the operator assigns schedules again.

-- +goose Up
ALTER TABLE ip_addresses
    DROP CONSTRAINT ip_addresses_warmup_schedule_id_fkey,
    DROP COLUMN warmup_schedule_id,
    DROP COLUMN warmup_idle_through;

DROP TABLE warmup_schedules;

-- +goose Down
CREATE TABLE warmup_schedules (
    id uuid DEFAULT uuidv7() NOT NULL,
    name character varying(100) NOT NULL,
    steps jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    updated_at timestamp with time zone DEFAULT CURRENT_TIMESTAMP NOT NULL,
    CONSTRAINT warmup_schedules_steps_check CHECK (((jsonb_typeof(steps) = 'array'::text) AND (jsonb_array_length(steps) > 0))),
    CONSTRAINT warmup_schedules_pkey PRIMARY KEY (id),
    CONSTRAINT warmup_schedules_name_key UNIQUE (name)
);

ALTER TABLE ip_addresses
    ADD COLUMN warmup_schedule_id uuid,
    ADD COLUMN warmup_idle_through timestamp with time zone,
    ADD CONSTRAINT ip_addresses_warmup_schedule_id_fkey
        FOREIGN KEY (warmup_schedule_id) REFERENCES warmup_schedules(id) ON DELETE RESTRICT;
