// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/quota"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the recipient-set operations read and write outside a transaction. *db.Queries
// implements it. Creates and member adds run in a transaction instead, because they hold the
// workspace while they check its limits.
type Store interface {
	GetRecipientSetByRef(ctx context.Context, arg db.GetRecipientSetByRefParams) (db.RecipientSet, error)
	ListRecipientSetsByTenant(ctx context.Context, arg db.ListRecipientSetsByTenantParams) ([]db.RecipientSet, error)
	ListRecipientSetsByTenantReverse(ctx context.Context, arg db.ListRecipientSetsByTenantReverseParams) ([]db.RecipientSet, error)
	ListFilteredRecipientSetsByTenant(ctx context.Context, arg db.ListFilteredRecipientSetsByTenantParams) ([]db.RecipientSet, error)
	ListFilteredRecipientSetsByTenantReverse(ctx context.Context, arg db.ListFilteredRecipientSetsByTenantReverseParams) ([]db.RecipientSet, error)
	UpdateRecipientSet(ctx context.Context, arg db.UpdateRecipientSetParams) (db.RecipientSet, error)
	DeleteRecipientSet(ctx context.Context, arg db.DeleteRecipientSetParams) (db.RecipientSet, error)
	ListRecipientSetMembers(ctx context.Context, arg db.ListRecipientSetMembersParams) ([]db.RecipientSetMember, error)
	ListRecipientSetMembersReverse(ctx context.Context, arg db.ListRecipientSetMembersReverseParams) ([]db.RecipientSetMember, error)
	ListFilteredRecipientSetMembers(ctx context.Context, arg db.ListFilteredRecipientSetMembersParams) ([]db.RecipientSetMember, error)
	ListFilteredRecipientSetMembersReverse(ctx context.Context, arg db.ListFilteredRecipientSetMembersReverseParams) ([]db.RecipientSetMember, error)
	DeleteRecipientSetMember(ctx context.Context, arg db.DeleteRecipientSetMemberParams) (db.RecipientSetMember, error)
	DeleteRecipientSetMembers(ctx context.Context, arg db.DeleteRecipientSetMembersParams) ([]db.RecipientSetMember, error)
}

// writeQueries are the generated queries a recipient-set write runs inside its transaction, where
// the workspace row is locked and the limits are read.
type writeQueries interface {
	quota.Queries
	LockTenantForRecipientSetMutation(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	GetRecipientSetByRef(ctx context.Context, arg db.GetRecipientSetByRefParams) (db.RecipientSet, error)
	CreateRecipientSet(ctx context.Context, arg db.CreateRecipientSetParams) (db.RecipientSet, error)
	ListExistingRecipientSetMembers(ctx context.Context, arg db.ListExistingRecipientSetMembersParams) ([]string, error)
	AddRecipientSetMembers(ctx context.Context, arg db.AddRecipientSetMembersParams) ([]db.RecipientSetMember, error)
}

// txRunner runs a write in one transaction over the queries it names. adaptTx widens
// api.TxRunner, whose closure sees the whole generated Querier, to it.
type txRunner interface {
	RunInTx(ctx context.Context, fn func(writeQueries) error) error
}

// adaptTx is an api.TxRunner as a txRunner.
type adaptTx struct {
	runner api.TxRunner
}

func (a adaptTx) RunInTx(ctx context.Context, fn func(writeQueries) error) error {
	return a.runner.RunInTx(ctx, func(q db.Querier) error { return fn(q) })
}

// Options are what a Service is built from. Both are required.
type Options struct {
	Store Store
	Tx    api.TxRunner
}

// Service holds the recipient-set operations.
type Service struct {
	store Store
	tx    txRunner
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("recipientset: store and transactions are required")
	}
	return &Service{store: opts.Store, tx: adaptTx{opts.Tx}}, nil
}

// CreateInput is a recipient set to create. A nil text field is absent.
type CreateInput struct {
	SetRef      string
	DisplayName *string
	Description *string
}

// Create adds a recipient set to the workspace, holding the workspace so two requests cannot both
// pass the same limit.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, in CreateInput) (db.RecipientSet, error) {
	ref, err := setRef(in.SetRef)
	if err != nil {
		return db.RecipientSet{}, err
	}
	displayName, err := normalizeText(in.DisplayName, "display_name", maxDisplayNameRunes)
	if err != nil {
		return db.RecipientSet{}, err
	}
	description, err := normalizeText(in.Description, "description", maxDescriptionRunes)
	if err != nil {
		return db.RecipientSet{}, err
	}
	params := db.CreateRecipientSetParams{TenantID: t.ID, SetRef: ref, DisplayName: displayName, Description: description}
	var created db.RecipientSet
	err = s.tx.RunInTx(ctx, func(q writeQueries) error {
		var err error
		created, err = createInTx(ctx, q, params)
		return err
	})
	if err != nil {
		return db.RecipientSet{}, err
	}
	return created, nil
}

// createInTx creates the set with the workspace locked: it refuses a reference the workspace
// already uses before checking the set limit, so a retry is a conflict rather than a quota answer.
func createInTx(ctx context.Context, q writeQueries, params db.CreateRecipientSetParams) (db.RecipientSet, error) {
	if err := lockWorkspace(ctx, q, params.TenantID); err != nil {
		return db.RecipientSet{}, err
	}
	_, err := q.GetRecipientSetByRef(ctx, db.GetRecipientSetByRefParams{TenantID: params.TenantID, SetRef: params.SetRef})
	switch {
	case err == nil:
		return db.RecipientSet{}, ErrAlreadyExists
	case !errors.Is(err, pgx.ErrNoRows):
		return db.RecipientSet{}, fmt.Errorf("recipientset: check for an existing set: %w", err)
	}
	if err := checkSetQuota(ctx, q, params.TenantID); err != nil {
		return db.RecipientSet{}, err
	}
	created, err := q.CreateRecipientSet(ctx, params)
	if err != nil {
		if api.IsUniqueViolation(err) {
			return db.RecipientSet{}, ErrAlreadyExists
		}
		return db.RecipientSet{}, fmt.Errorf("recipientset: insert: %w", err)
	}
	return created, nil
}

// lockWorkspace holds the workspace row for the rest of the transaction, serializing the writes
// that check its limits.
func lockWorkspace(ctx context.Context, q writeQueries, tenantID uuid.UUID) error {
	if _, err := q.LockTenantForRecipientSetMutation(ctx, tenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return tenant.ErrNotFound
		}
		return fmt.Errorf("recipientset: lock workspace: %w", err)
	}
	return nil
}

// Get returns the workspace's recipient set.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, ref string) (db.RecipientSet, error) {
	ref, err := setRefForRead(ref)
	if err != nil {
		return db.RecipientSet{}, err
	}
	return s.get(ctx, t, ref)
}

// get reads a set whose reference is already normalized.
func (s *Service) get(ctx context.Context, t tenant.Tenant, ref string) (db.RecipientSet, error) {
	set, err := s.store.GetRecipientSetByRef(ctx, db.GetRecipientSetByRefParams{TenantID: t.ID, SetRef: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.RecipientSet{}, ErrNotFound
	}
	if err != nil {
		return db.RecipientSet{}, fmt.Errorf("recipientset: read: %w", err)
	}
	return set, nil
}

// Update replaces the set's writable metadata. The set reference is immutable.
func (s *Service) Update(ctx context.Context, t tenant.Tenant, ref string, displayName, description *string) (db.RecipientSet, error) {
	ref, err := setRef(ref)
	if err != nil {
		return db.RecipientSet{}, err
	}
	display, err := normalizeText(displayName, "display_name", maxDisplayNameRunes)
	if err != nil {
		return db.RecipientSet{}, err
	}
	desc, err := normalizeText(description, "description", maxDescriptionRunes)
	if err != nil {
		return db.RecipientSet{}, err
	}
	updated, err := s.store.UpdateRecipientSet(ctx, db.UpdateRecipientSetParams{
		DisplayName: display, Description: desc, TenantID: t.ID, SetRef: ref,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.RecipientSet{}, ErrNotFound
	}
	if err != nil {
		return db.RecipientSet{}, fmt.Errorf("recipientset: update: %w", err)
	}
	return updated, nil
}

// Delete removes the set; the schema cascades its members. The schema refuses while a published
// routing script declares the set.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, ref string) error {
	ref, err := setRefForRead(ref)
	if err != nil {
		return err
	}
	_, err = s.store.DeleteRecipientSet(ctx, db.DeleteRecipientSetParams{TenantID: t.ID, SetRef: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if constraintOn(err, constraintReferenced) {
		return ErrReferenced
	}
	if err != nil {
		return fmt.Errorf("recipientset: delete: %w", err)
	}
	return nil
}
