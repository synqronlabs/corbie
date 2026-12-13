// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package member is the control plane's member resource: a workspace's members and their roles.
// Every workspace keeps at least one owner: each change locks the workspace row, then counts owners,
// in one transaction (docs/design/identity.md, "Membership").
package member

import (
	"context"
	"errors"
	"fmt"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the member operations read outside a transaction. *db.Queries implements it.
type Store interface {
	ListMembersPage(ctx context.Context, arg db.ListMembersPageParams) ([]db.ListMembersPageRow, error)
}

// Service holds the member operations.
type Service struct {
	store Store
	tx    api.TxRunner
}

// Options are what a Service is built from. Both are required.
type Options struct {
	Store Store
	Tx    api.TxRunner
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("member: store and transactions are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx}, nil
}

// Member is a workspace member.
type Member struct {
	UserID      uuid.UUID
	DisplayName string
	Email       *string
	Role        identity.Role
	JoinedAt    time.Time
}

// List returns one page of the workspace's members in the order they joined: page.Limit rows, for
// api.Paginate; the cursor is the join time and the user ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, page api.Page) ([]Member, error) {
	params := db.ListMembersPageParams{TenantID: t.ID, RowLimit: page.Limit()}
	if page.HasCursor() {
		joined, err := time.Parse(time.RFC3339Nano, page.Cursor[0])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		after, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterCreatedAt, params.AfterUserID = true, pgtype.Timestamptz{Time: joined, Valid: true}, after
	}
	rows, err := s.store.ListMembersPage(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("member: list: %w", err)
	}
	out := make([]Member, len(rows))
	for i, row := range rows {
		out[i] = Member{UserID: row.UserID, DisplayName: row.DisplayName, Email: row.Email, Role: identity.Role(row.Role), JoinedAt: row.CreatedAt}
	}
	return out, nil
}

// Cursor is a member's place in the list.
func Cursor(m Member) []string {
	return []string{m.JoinedAt.UTC().Format(time.RFC3339Nano), m.UserID.String()}
}

// ReplaceRole changes the member's role. Only an owner changes an owner or makes one, and the last
// owner keeps the role.
func (s *Service) ReplaceRole(ctx context.Context, t tenant.Tenant, actor identity.Principal, userID uuid.UUID, role identity.Role) (Member, error) {
	if !role.Valid() {
		return Member{}, api.Invalidf("role must be owner, admin, or operator")
	}
	var updated Member
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := lockMember(ctx, q, t.ID, userID)
		if err != nil {
			return err
		}
		if (current.Role == identity.RoleOwner || role == identity.RoleOwner) && !isOwner(actor) {
			return ErrOwnerOnly
		}
		if current.Role == identity.RoleOwner && role != identity.RoleOwner {
			if err := keepAnOwner(ctx, q, t.ID); err != nil {
				return err
			}
		}
		if _, err := q.UpdateMemberRole(ctx, db.UpdateMemberRoleParams{TenantID: t.ID, UserID: userID, Role: string(role)}); err != nil {
			return fmt.Errorf("member: update role: %w", err)
		}
		actorID, actorKind := identity.AuditActor(actor)
		if err := identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &t.ID, ActorID: actorID, ActorKind: actorKind,
			Action: "member.role", ResourceType: "member", ResourceID: userID.String(), Status: "success",
			Details: map[string]any{"from": string(current.Role), "to": string(role)},
		}); err != nil {
			return err
		}
		current.Role = role
		updated = current
		return nil
	})
	return updated, err
}

// Remove removes the membership, not the user. Only an owner removes an owner, and the last owner
// stays.
func (s *Service) Remove(ctx context.Context, t tenant.Tenant, actor identity.Principal, userID uuid.UUID) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := lockMember(ctx, q, t.ID, userID)
		if err != nil {
			return err
		}
		if current.Role == identity.RoleOwner {
			if !isOwner(actor) {
				return ErrOwnerOnly
			}
			if err := keepAnOwner(ctx, q, t.ID); err != nil {
				return err
			}
		}
		if _, err := q.DeleteMember(ctx, db.DeleteMemberParams{TenantID: t.ID, UserID: userID}); err != nil {
			return fmt.Errorf("member: delete: %w", err)
		}
		actorID, actorKind := identity.AuditActor(actor)
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &t.ID, ActorID: actorID, ActorKind: actorKind,
			Action: "member.remove", ResourceType: "member", ResourceID: userID.String(), Status: "success",
			Details: map[string]any{"role": string(current.Role)},
		})
	})
}

// lockMember locks the workspace row, serializing every membership change in it, and reads the
// member.
func lockMember(ctx context.Context, q db.Querier, tenantID, userID uuid.UUID) (Member, error) {
	if _, err := q.LockTenantMembers(ctx, tenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Member{}, tenant.ErrNotFound
		}
		return Member{}, fmt.Errorf("member: lock workspace: %w", err)
	}
	row, err := q.GetMember(ctx, db.GetMemberParams{TenantID: tenantID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Member{}, ErrNotFound
	}
	if err != nil {
		return Member{}, fmt.Errorf("member: read: %w", err)
	}
	return Member{UserID: row.UserID, DisplayName: row.DisplayName, Email: row.Email, Role: identity.Role(row.Role), JoinedAt: row.CreatedAt}, nil
}

// keepAnOwner refuses a change that removes an owner when the workspace has no other.
func keepAnOwner(ctx context.Context, q db.Querier, tenantID uuid.UUID) error {
	owners, err := q.CountOwners(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("member: count owners: %w", err)
	}
	if owners <= 1 {
		return ErrLastOwner
	}
	return nil
}

// isOwner reports whether the principal acts as an owner of the operation's workspace: a person
// with the owner role. An API token never does.
func isOwner(p identity.Principal) bool {
	return p.Kind == identity.Human && p.Role == identity.RoleOwner
}
