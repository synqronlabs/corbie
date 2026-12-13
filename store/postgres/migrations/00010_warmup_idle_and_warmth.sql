-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Warmup follows idleness and weighs pool choice (core/docs/design/delivery.md, "Warmup and
-- throttling"; decided with the operator on 2026-12-12, #99 and #101).
--
-- warmup_idle_through is how far the scheduler has counted an IP's idle time: every 14 full idle
-- days after max(last send, warmup start, this mark) move the IP back one warmup step, by moving
-- warmup_started_at forward, and move this mark 14 days on. A new placement clears it.
--
-- ip_pool_warmth is each pool's average warmth over its active IPs, which scales the pool's
-- weight at acceptance. An IP's warmth is its cap today divided by its schedule's final cap,
-- computed as the edge agent computes the cap (service/edge/warmup.go); an IP with no schedule or
-- no start is warm.

-- +goose Up
ALTER TABLE ip_addresses ADD COLUMN warmup_idle_through timestamp with time zone;

CREATE VIEW ip_pool_warmth AS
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

-- +goose Down
DROP VIEW ip_pool_warmth;
ALTER TABLE ip_addresses DROP COLUMN warmup_idle_through;
