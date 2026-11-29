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
