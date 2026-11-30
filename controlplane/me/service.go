// Package me is the control plane's resource for the signed-in person outside any workspace: who
// they are and where they belong, signing out, and creating a workspace they own.
package me

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the operations read. *db.Queries implements it.
type Store interface {
	GetUser(ctx context.Context, id uuid.UUID) (db.User, error)
	ListMembershipsByUser(ctx context.Context, userID uuid.UUID) ([]db.ListMembershipsByUserRow, error)
}

// SessionRevoker ends a session. *identity.Sessions implements it.
type SessionRevoker interface {
	Revoke(ctx context.Context, id uuid.UUID) error
}

// Service holds the operations.
type Service struct {
	store    Store
	tx       api.TxRunner
	sessions SessionRevoker
}

// NewService checks the dependencies and returns the Service.
func NewService(store Store, tx api.TxRunner, sessions SessionRevoker) (*Service, error) {
	if store == nil || tx == nil || sessions == nil {
		return nil, errors.New("me: store, transactions, and sessions are required")
	}
	return &Service{store: store, tx: tx, sessions: sessions}, nil
}

// Me is the signed-in person and the workspaces they belong to.
type Me struct {
	User        db.User
	Memberships []db.ListMembershipsByUserRow
}

// Get returns the signed-in person and their memberships.
func (s *Service) Get(ctx context.Context, p identity.Principal) (Me, error) {
	user, err := s.store.GetUser(ctx, p.UserID)
	if err != nil {
		return Me{}, fmt.Errorf("me: read user: %w", err)
	}
	memberships, err := s.store.ListMembershipsByUser(ctx, p.UserID)
	if err != nil {
		return Me{}, fmt.Errorf("me: list memberships: %w", err)
	}
	return Me{User: user, Memberships: memberships}, nil
}

// SignOut revokes the session the request was made with.
func (s *Service) SignOut(ctx context.Context, p identity.Principal) error {
	return s.sessions.Revoke(ctx, p.SessionID)
}

// CreateWorkspace creates an active workspace with the person as its first owner, together.
func (s *Service) CreateWorkspace(ctx context.Context, p identity.Principal, slug string) (tenant.Tenant, error) {
	var created tenant.Tenant
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		row, err := q.CreateTenant(ctx, slug)
		if api.IsUniqueViolation(err) {
			return tenant.ErrSlugTaken
		}
		if err != nil {
			return fmt.Errorf("me: create workspace: %w", err)
		}
		if _, err := q.CreateMember(ctx, db.CreateMemberParams{TenantID: row.ID, UserID: p.UserID, Role: string(identity.RoleOwner)}); err != nil {
			return fmt.Errorf("me: add the first owner: %w", err)
		}
		created = tenant.Tenant{ID: row.ID, Slug: row.Slug, State: tenant.Active, CreatedAt: row.CreatedAt.Time.UTC()}
		return nil
	})
	return created, err
}
