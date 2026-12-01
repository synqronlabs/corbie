// Package credential is the control plane's listener credential resource: the usernames and secrets
// that authenticate a client to one listener. A submission listener's credential authenticates SMTP
// submission and an MTA listener's authenticates the client notification channel. A secret is
// generated once, returned once, and kept only as a hash (core/ARCHITECTURE.md, "Control plane").
package credential

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the credential operations read and write. *db.Queries implements it.
type Store interface {
	LockTenantForCredentialCreate(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
	CreateListenerCredential(ctx context.Context, arg db.CreateListenerCredentialParams) (db.ListenerCredential, error)
	ListListenerCredentialsByListener(ctx context.Context, arg db.ListListenerCredentialsByListenerParams) ([]db.ListenerCredential, error)
	DeleteListenerCredentialByListener(ctx context.Context, arg db.DeleteListenerCredentialByListenerParams) (db.ListenerCredential, error)
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
	CountListenerCredentialsByListener(ctx context.Context, listenerID uuid.UUID) (int64, error)
}

// Options are what a Service is built from. Both are required.
type Options struct {
	Store Store
	Tx    api.TxRunner
}

// Service holds the listener credential operations.
type Service struct {
	store Store
	tx    api.TxRunner
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("credential: store and transactions are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx}, nil
}

// List returns one page of a listener's credentials in ID order, page.Limit rows, for
// api.Paginate; the cursor is the credential's ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID, page api.Page) ([]db.ListenerCredential, error) {
	listener, err := s.resolveListener(ctx, t, listenerID)
	if err != nil {
		return nil, err
	}
	params := db.ListListenerCredentialsByListenerParams{
		ListenerID: listener.ID, TenantID: t.ID, Limit: page.Limit(),
	}
	if page.HasCursor() {
		afterID, err := uuid.Parse(page.Cursor[0])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterID = true, afterID
	}
	rows, err := s.store.ListListenerCredentialsByListener(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("credential: list: %w", err)
	}
	return rows, nil
}

// Delete removes a credential from the workspace's listener.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, listenerID, credentialID uuid.UUID) error {
	listener, err := s.resolveListener(ctx, t, listenerID)
	if err != nil {
		return err
	}
	_, err = s.store.DeleteListenerCredentialByListener(ctx, db.DeleteListenerCredentialByListenerParams{
		ID: credentialID, ListenerID: listener.ID, TenantID: t.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("credential: delete: %w", err)
	}
	return nil
}

// resolveListener returns a listener of the workspace that may carry a credential.
func (s *Service) resolveListener(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) (db.Listener, error) {
	row, err := s.store.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: listenerID, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Listener{}, ErrListenerNotFound
	}
	if err != nil {
		return db.Listener{}, fmt.Errorf("credential: read listener: %w", err)
	}
	if !listenerTypeAllowed(row.ListenerType) {
		return db.Listener{}, ErrListenerType
	}
	return row, nil
}
