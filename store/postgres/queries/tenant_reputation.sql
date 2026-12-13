-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: GetTenantReputationState :one
SELECT *
FROM tenant_reputation_states
WHERE tenant_id = $1;

-- name: GetEffectiveTenantReputationScore :one
SELECT COALESCE(s.score, 100)::int AS score
FROM tenants t
LEFT JOIN tenant_reputation_states s ON s.tenant_id = t.id
WHERE t.id = $1;

-- name: GetTenantReputationStateForTenant :one
SELECT
    t.id AS tenant_id,
    COALESCE(s.score, 100)::int AS score,
    COALESCE(s.consecutive_negative_count, 0)::int AS consecutive_negative_count,
    COALESCE(s.successful_delivery_count, 0)::bigint AS successful_delivery_count,
    COALESCE(s.successes_since_negative, 0)::bigint AS successes_since_negative,
    COALESCE(s.negative_feedback_count, 0)::bigint AS negative_feedback_count,
    s.last_positive_at,
    s.last_negative_at,
    s.updated_at
FROM tenants t
LEFT JOIN tenant_reputation_states s ON s.tenant_id = t.id
WHERE t.id = $1;

-- name: InsertTenantReputationEvent :one
INSERT INTO tenant_reputation_events (
    tenant_id,
    listener_id,
    source_event_id,
    source_type,
    signal_type,
    delta,
    score_before,
    score_after,
    occurred_at
) VALUES (
    $1,
    sqlc.narg('listener_id'),
    $2,
    $3,
    sqlc.narg('signal_type'),
    $4,
    sqlc.narg('score_before'),
    sqlc.narg('score_after'),
    $5
)
ON CONFLICT (source_event_id) DO NOTHING
RETURNING *;

-- name: ApplyTenantReputationDelta :one
WITH state AS (
    INSERT INTO tenant_reputation_states (
        tenant_id,
        score,
        consecutive_negative_count,
        successful_delivery_count,
        successes_since_negative,
        negative_feedback_count,
        last_positive_at,
        last_negative_at,
        updated_at
    ) VALUES (
        sqlc.arg('tenant_id'),
        GREATEST(0, LEAST(100, 100 + sqlc.arg('delta')::int)),
        CASE WHEN sqlc.arg('delta')::int < 0 THEN 1 ELSE 0 END,
        sqlc.arg('successful_delivery_count')::bigint,
        CASE WHEN sqlc.arg('delta')::int < 0 THEN 0 ELSE sqlc.arg('successful_delivery_count')::bigint END,
        sqlc.arg('negative_feedback_count')::bigint,
        CASE WHEN sqlc.arg('successful_delivery_count')::bigint > 0 THEN sqlc.arg('occurred_at')::timestamptz ELSE NULL END,
        CASE WHEN sqlc.arg('delta')::int < 0 THEN sqlc.arg('occurred_at')::timestamptz ELSE NULL END,
        CURRENT_TIMESTAMP
    )
    ON CONFLICT (tenant_id) DO UPDATE SET
        score = GREATEST(0, LEAST(100, tenant_reputation_states.score + sqlc.arg('delta')::int)),
        consecutive_negative_count = CASE
            WHEN sqlc.arg('delta')::int < 0 THEN tenant_reputation_states.consecutive_negative_count + 1
            WHEN sqlc.arg('successful_delivery_count')::bigint > 0 THEN 0
            ELSE tenant_reputation_states.consecutive_negative_count
        END,
        successful_delivery_count = tenant_reputation_states.successful_delivery_count + sqlc.arg('successful_delivery_count')::bigint,
        successes_since_negative = CASE
            WHEN sqlc.arg('delta')::int < 0 THEN 0
            WHEN sqlc.arg('successful_delivery_count')::bigint > 0 THEN tenant_reputation_states.successes_since_negative + sqlc.arg('successful_delivery_count')::bigint
            ELSE tenant_reputation_states.successes_since_negative
        END,
        negative_feedback_count = tenant_reputation_states.negative_feedback_count + sqlc.arg('negative_feedback_count')::bigint,
        last_positive_at = CASE
            WHEN sqlc.arg('successful_delivery_count')::bigint > 0 THEN GREATEST(COALESCE(tenant_reputation_states.last_positive_at, sqlc.arg('occurred_at')::timestamptz), sqlc.arg('occurred_at')::timestamptz)
            ELSE tenant_reputation_states.last_positive_at
        END,
        last_negative_at = CASE
            WHEN sqlc.arg('delta')::int < 0 THEN GREATEST(COALESCE(tenant_reputation_states.last_negative_at, sqlc.arg('occurred_at')::timestamptz), sqlc.arg('occurred_at')::timestamptz)
            ELSE tenant_reputation_states.last_negative_at
        END,
        updated_at = CURRENT_TIMESTAMP
    RETURNING *
)
SELECT *
FROM state;

-- name: CountTenantUnsubscribeFeedbackSince :one
SELECT COUNT(*)::bigint
FROM feedback_signals
WHERE tenant_id = $1
  AND occurred_at >= $2
  AND signal_type IN ('one_click_unsubscribe', 'list_unsubscribe');
