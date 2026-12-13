-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- Default limits for the public operations that identity and connected apps expose before a
-- caller has a workspace: sign-in, code exchange, workspace creation, and the device-flow
-- verification screen. They are enforced by controlplane/server's request middleware like every
-- other seeded operation.

-- +goose Up
INSERT INTO control_plane_operation_rate_limits (operation_id, requests_per_minute, burst) VALUES
    ('startSignIn', 120, 30),
    ('completeSignIn', 120, 30),
    ('exchangeSignInCode', 60, 20),
    ('createWorkspace', 10, 5),
    ('getConnectedAppVerification', 60, 20),
    ('decideConnectedAppVerification', 30, 10),
    ('enrollEdgeAgent', 10, 5)
ON CONFLICT (operation_id) DO NOTHING;

-- +goose Down
DELETE FROM control_plane_operation_rate_limits
WHERE operation_id IN (
    'startSignIn',
    'completeSignIn',
    'exchangeSignInCode',
    'createWorkspace',
    'getConnectedAppVerification',
    'decideConnectedAppVerification',
    'enrollEdgeAgent'
);
