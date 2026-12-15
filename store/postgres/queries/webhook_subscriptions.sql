-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- name: LockListenerForWebhookSubscriptionCreate :one
-- Locks the listener for the rest of the transaction, so two creates cannot both pass its quota.
SELECT id
FROM listeners
WHERE id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id')
FOR UPDATE;

-- name: CountWebhookSubscriptionsByListener :one
SELECT COUNT(*)::bigint
FROM webhook_subscriptions
WHERE listener_id = sqlc.arg('listener_id');

-- name: CreateWebhookSubscription :one
INSERT INTO webhook_subscriptions (tenant_id, listener_id, webhook_endpoint_id, event_types)
VALUES (sqlc.arg('tenant_id'), sqlc.arg('listener_id'), sqlc.arg('webhook_endpoint_id'), sqlc.arg('event_types')::text[])
RETURNING *;

-- name: GetWebhookSubscriptionByListener :one
SELECT *
FROM webhook_subscriptions
WHERE id = sqlc.arg('id')
  AND listener_id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id');

-- name: ListWebhookSubscriptionsByListener :many
SELECT *
FROM webhook_subscriptions
WHERE listener_id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id')
  AND (NOT sqlc.arg('has_cursor')::boolean OR id > sqlc.arg('after_id')::uuid)
ORDER BY id
LIMIT sqlc.arg('limit');

-- name: UpdateWebhookSubscriptionEventTypes :one
UPDATE webhook_subscriptions
SET event_types = sqlc.arg('event_types')::text[]
WHERE id = sqlc.arg('id')
  AND listener_id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id')
RETURNING *;

-- name: DeleteWebhookSubscriptionByListener :execrows
DELETE FROM webhook_subscriptions
WHERE id = sqlc.arg('id')
  AND listener_id = sqlc.arg('listener_id')
  AND tenant_id = sqlc.arg('tenant_id');

-- name: ListWebhookSubscriptionConsumers :many
-- Every subscription, across workspaces, in id order, with what its NATS consumer is built from.
-- Only the control plane's convergence of subscription consumers reads it; no request reaches it.
SELECT id, tenant_id, listener_id, created_at
FROM webhook_subscriptions
WHERE id > sqlc.arg('after_id')::uuid
ORDER BY id
LIMIT sqlc.arg('limit');

-- name: ListExistingWebhookSubscriptionIDs :many
-- Which of the given subscriptions still exist, across workspaces. Only the control plane's
-- convergence reads it, to remove the consumers of deleted subscriptions; it returns ids alone.
SELECT id
FROM webhook_subscriptions
WHERE id = ANY(sqlc.arg('ids')::uuid[]);

-- name: ListWebhookSubscriptionTargets :many
-- Every subscription whose endpoint is active, with the endpoint. It spans workspaces: the
-- webhooks service delivers for all of them, and each row carries its own tenant_id, which every
-- secret read is scoped to.
SELECT
    s.id AS subscription_id,
    s.tenant_id,
    s.listener_id,
    s.event_types,
    w.id AS webhook_id,
    w.target_url,
    w.vault_path,
    w.signing_kid,
    w.credential_header,
    w.credential_vault_path
FROM webhook_subscriptions AS s
JOIN webhook_endpoints AS w
  ON w.tenant_id = s.tenant_id AND w.id = s.webhook_endpoint_id
WHERE w.is_active
ORDER BY s.id;
