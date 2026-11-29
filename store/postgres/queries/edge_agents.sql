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
