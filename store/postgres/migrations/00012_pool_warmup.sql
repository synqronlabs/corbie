-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Warmup belongs to the pool (core/docs/design/delivery.md, "Warmup and throttling"; decided with
-- the operator on 2026-12-13). A pool's warmup_steps is a JSON array of {"day": n, "daily_cap": n}
-- objects, day 1 first, days increasing and caps never falling; a pool without steps sends without
-- a cap. A relay pool has none: smarthosts judge the relay's credentials, not the sending IP.
--
-- An IP's warmup_started_at is when it first became active in its pool, or an earlier date the
-- operator gave for an IP that is already warm. An active IP placed before this migration counts
-- from when it was recorded, so steps added to its pool later do not ramp it again.
--
-- This migration only expands: the previous image still writes warmup_schedule_id and
-- warmup_idle_through and reads warmup_schedules. 00014 drops them, now that no running image
-- uses them (issue #125).

-- +goose Up
ALTER TABLE ip_pools
    ADD COLUMN warmup_steps jsonb,
    ADD CONSTRAINT ip_pools_warmup_steps_check CHECK (
        warmup_steps IS NULL
        OR (jsonb_typeof(warmup_steps) = 'array' AND jsonb_array_length(warmup_steps) > 0)
    ),
    ADD CONSTRAINT ip_pools_relay_warmup_check CHECK (stream_type <> 'relay' OR warmup_steps IS NULL);

UPDATE ip_addresses
SET warmup_started_at = COALESCE(created_at, CURRENT_TIMESTAMP)
WHERE status = 'active'
  AND warmup_started_at IS NULL;

CREATE OR REPLACE VIEW ip_pool_warmth AS
SELECT
    address.pool_id,
    AVG(
        CASE
            WHEN pool.warmup_steps IS NULL OR address.warmup_started_at IS NULL THEN 1.0
            ELSE LEAST(
                1.0,
                COALESCE(reached.daily_cap, (pool.warmup_steps -> 0 ->> 'daily_cap')::double precision)
                    / NULLIF((pool.warmup_steps -> -1 ->> 'daily_cap')::double precision, 0)
            )
        END
    )::double precision AS warmth
FROM ip_addresses AS address
JOIN ip_pools AS pool ON pool.id = address.pool_id
LEFT JOIN LATERAL (
    SELECT (step ->> 'daily_cap')::double precision AS daily_cap
    FROM jsonb_array_elements(pool.warmup_steps) AS step
    WHERE (step ->> 'day')::integer <= GREATEST(
        floor(extract(epoch FROM CURRENT_TIMESTAMP - address.warmup_started_at) / 86400)::integer + 1,
        1
    )
    ORDER BY (step ->> 'day')::integer DESC
    LIMIT 1
) AS reached ON TRUE
WHERE address.status = 'active'
GROUP BY address.pool_id;

-- +goose Down
CREATE OR REPLACE VIEW ip_pool_warmth AS
SELECT
    address.pool_id,
    AVG(
        CASE
            WHEN schedule.id IS NULL OR address.warmup_started_at IS NULL THEN 1.0
            ELSE LEAST(
                1.0,
                COALESCE(reached.daily_cap, (schedule.steps -> 0 ->> 'daily_cap')::double precision)
                    / NULLIF((schedule.steps -> -1 ->> 'daily_cap')::double precision, 0)
            )
        END
    )::double precision AS warmth
FROM ip_addresses AS address
LEFT JOIN warmup_schedules AS schedule ON schedule.id = address.warmup_schedule_id
LEFT JOIN LATERAL (
    SELECT (step ->> 'daily_cap')::double precision AS daily_cap
    FROM jsonb_array_elements(schedule.steps) AS step
    WHERE (step ->> 'day')::integer <= GREATEST(
        floor(extract(epoch FROM CURRENT_TIMESTAMP - address.warmup_started_at) / 86400)::integer + 1,
        1
    )
    ORDER BY (step ->> 'day')::integer DESC
    LIMIT 1
) AS reached ON TRUE
WHERE address.status = 'active'
  AND address.pool_id IS NOT NULL
GROUP BY address.pool_id;

ALTER TABLE ip_pools
    DROP CONSTRAINT ip_pools_relay_warmup_check,
    DROP CONSTRAINT ip_pools_warmup_steps_check,
    DROP COLUMN warmup_steps;
