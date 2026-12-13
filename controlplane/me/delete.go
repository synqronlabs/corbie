// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package me

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// DeleteAccount deletes the signed-in user's empty account. It refuses while the user belongs to a
// workspace or approved a connected-app installation, because deleting the user cascades both. The
// user's identities and sessions cascade with the row; invites they accepted and audit rows survive.
func (s *Service) DeleteAccount(ctx context.Context, p identity.Principal) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.LockUser(ctx, p.UserID); errors.Is(err, pgx.ErrNoRows) {
			return identity.ErrUnauthenticated
		} else if err != nil {
			return fmt.Errorf("me: lock user: %w", err)
		}
		memberships, err := q.CountUserMemberships(ctx, p.UserID)
		if err != nil {
			return fmt.Errorf("me: count memberships: %w", err)
		}
		if memberships > 0 {
			return ErrAccountNotEmpty
		}
		installations, err := q.CountInstallationsApprovedBy(ctx, p.UserID)
		if err != nil {
			return fmt.Errorf("me: count approved installations: %w", err)
		}
		if installations > 0 {
			return ErrAccountNotEmpty
		}
		if err := identity.RecordAudit(ctx, q, identity.AuditEvent{
			ActorID: p.UserID.String(), ActorKind: identity.AuditHuman,
			Action: "user.delete", ResourceType: "user", ResourceID: p.UserID.String(), Status: "success",
		}); err != nil {
			return err
		}
		deleted, err := q.DeleteUser(ctx, p.UserID)
		if err != nil {
			return fmt.Errorf("me: delete user: %w", err)
		}
		if deleted == 0 {
			return identity.ErrUnauthenticated
		}
		return nil
	})
}
