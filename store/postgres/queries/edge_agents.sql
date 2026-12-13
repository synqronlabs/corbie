-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: CreateEnrollingAgent :one
-- An enrollment names one host and stores only the token's hash. Exchanging it activates the
-- agent; the token is gone after that.
INSERT INTO edge_agents (name, enrollment_token_hash, enrollment_expires_at)
VALUES (sqlc.arg('name'), sqlc.arg('enrollment_token_hash'), sqlc.arg('enrollment_expires_at'))
RETURNING *;

-- name: GetEdgeAgent :one
SELECT * FROM edge_agents
WHERE id = $1;

-- name: GetEdgeAgentByEnrollmentTokenHash :one
SELECT * FROM edge_agents
WHERE enrollment_token_hash = $1
  AND status = 'enrolling';

-- name: ListEdgeAgents :many
SELECT * FROM edge_agents AS agents
WHERE NOT sqlc.arg('has_cursor')::boolean
   OR lower(agents.name) > lower(sqlc.arg('after_name')::text)
   OR (lower(agents.name) = lower(sqlc.arg('after_name')::text) AND agents.id > sqlc.arg('after_id')::uuid)
ORDER BY lower(agents.name), agents.id
LIMIT sqlc.arg('limit');

-- name: ListActiveEdgeAgents :many
-- Every agent whose configuration the journal republishes. A revoked agent has no entry.
SELECT * FROM edge_agents
WHERE status = 'active'
ORDER BY id;

-- name: ActivateEdgeAgent :one
-- A single-use exchange: only an enrolling agent activates, and only once. A second exchange
-- finds no row.
UPDATE edge_agents
SET status = 'active',
    credential_ref = sqlc.arg('credential_ref'),
    enrollment_token_hash = NULL,
    enrollment_expires_at = NULL,
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND status = 'enrolling'
RETURNING *;

-- name: SetEdgeAgentCredential :one
UPDATE edge_agents
SET credential_ref = sqlc.arg('credential_ref'),
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND status = 'active'
RETURNING *;

-- name: RevokeEdgeAgent :one
UPDATE edge_agents
SET status = 'revoked',
    credential_ref = NULL,
    enrollment_token_hash = NULL,
    enrollment_expires_at = NULL,
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND status <> 'revoked'
RETURNING *;

-- name: RecordEdgeAgentReport :one
UPDATE edge_agents
SET version = sqlc.arg('version'),
    last_seen_at = sqlc.arg('last_seen_at'),
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND status = 'active'
RETURNING *;

-- name: BumpEdgeAgentGeneration :one
-- The agent reconnects on a generation change so the auth callout grants its new pools.
UPDATE edge_agents
SET config_generation = config_generation + 1,
    updated_at = CURRENT_TIMESTAMP
WHERE id = $1
  AND status = 'active'
RETURNING *;

-- name: ListActiveEdgeAgentsByCredential :many
-- The auth callout admits an agent by the public nkey it signed the server's nonce with. Only an
-- active agent is returned: an enrolling or revoked one is refused. credential_ref has no unique
-- index, so the callout refuses a key that more than one agent holds.
SELECT id, name, config_generation
FROM edge_agents
WHERE credential_ref = $1 AND status = 'active'
LIMIT 2;

-- name: ListEdgeAgentPoolIDs :many
-- The pools an agent pulls from are the pools its IPs are in (core/docs/design/delivery.md, "The
-- agent-to-pool relationship"). A paused IP keeps its pool, so its agent keeps the grant.
SELECT DISTINCT pool_id::uuid AS pool_id
FROM ip_addresses
WHERE agent_id = $1 AND pool_id IS NOT NULL
ORDER BY pool_id;

-- name: AuthorizeRelayCredentialFetch :one
-- May this agent fetch a workspace's relay credentials for a task it fetched from this pool? Only
-- when the agent is active and holds an IP in the pool, and the pool is one the workspace's relay
-- may leave from: a pool the workspace leases, or a relay pool no workspace leases
-- (core/docs/design/delivery.md, "Smarthost relays").
SELECT
    EXISTS (
        SELECT 1
        FROM edge_agents AS agents
        JOIN ip_addresses AS ips ON ips.agent_id = agents.id
        WHERE agents.id = sqlc.arg('agent_id')
          AND agents.status = 'active'
          AND ips.pool_id = sqlc.arg('pool_id')
    )::boolean AS agent_holds_pool,
    (
        EXISTS (
            SELECT 1
            FROM dedicated_ip_leases AS leases
            WHERE leases.pool_id = sqlc.arg('pool_id')
              AND leases.tenant_id = sqlc.arg('tenant_id')
        )
        OR EXISTS (
            SELECT 1
            FROM ip_pools AS pools
            WHERE pools.id = sqlc.arg('pool_id')
              AND pools.stream_type = 'relay'
              AND NOT EXISTS (SELECT 1 FROM dedicated_ip_leases AS leases WHERE leases.pool_id = pools.id)
        )
    )::boolean AS pool_serves_workspace;
