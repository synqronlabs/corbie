// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// BatchResult is what a batch add or delete did: how many entries the caller sent, how many
// distinct addresses they named after normalization, and how many of those the operation changed
// or found absent.
type BatchResult struct {
	Requested  int
	Normalized int
	Added      int
	Existing   int
	Deleted    int
	Missing    int
}

// AddMember adds one address to the set. It is not idempotent: a repeated add is a conflict, so
// the caller knows the address was already there.
func (s *Service) AddMember(ctx context.Context, t tenant.Tenant, ref, address string) (db.RecipientSet, db.RecipientSetMember, error) {
	normalized, err := normalizeMember(address, "email_address")
	if err != nil {
		return db.RecipientSet{}, db.RecipientSetMember{}, err
	}
	ref, err = setRefForRead(ref)
	if err != nil {
		return db.RecipientSet{}, db.RecipientSetMember{}, err
	}
	set, added, err := s.addMembers(ctx, t, ref, []string{normalized}, true)
	if err != nil {
		return db.RecipientSet{}, db.RecipientSetMember{}, err
	}
	if len(added) == 0 {
		return db.RecipientSet{}, db.RecipientSetMember{}, ErrMemberExists
	}
	return set, added[0], nil
}

// BatchAddMembers adds every address the set does not already hold, and reports the ones it did.
// Repeating the call adds nothing and changes nothing, so a caller may retry it.
func (s *Service) BatchAddMembers(ctx context.Context, t tenant.Tenant, ref string, raw []string) (BatchResult, error) {
	ref, err := setRefForRead(ref)
	if err != nil {
		return BatchResult{}, err
	}
	addresses, requested, err := normalizeMemberBatch(raw)
	if err != nil {
		return BatchResult{}, err
	}
	_, added, err := s.addMembers(ctx, t, ref, addresses, false)
	if err != nil {
		return BatchResult{}, err
	}
	return BatchResult{Requested: requested, Normalized: len(addresses), Added: len(added), Existing: len(addresses) - len(added)}, nil
}

// DeleteMember removes one address from the set.
func (s *Service) DeleteMember(ctx context.Context, t tenant.Tenant, ref, address string) error {
	ref, err := setRefForRead(ref)
	if err != nil {
		return err
	}
	normalized, normalizeErr := normalizeMember(address, "email_address")
	if normalizeErr != nil {
		// The contract parses email_address before the handler runs, and this operation declares no
		// validation failure; an address that cannot name a member is not found.
		return ErrMemberNotFound
	}
	_, err = s.store.DeleteRecipientSetMember(ctx, db.DeleteRecipientSetMemberParams{
		TenantID: t.ID, SetRef: ref, EmailAddress: normalized,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrMemberNotFound
	}
	if err != nil {
		return fmt.Errorf("recipientset: delete member: %w", err)
	}
	return nil
}

// BatchDeleteMembers removes the addresses the set holds and reports the ones it does not. A set
// the workspace does not have is not found rather than an empty result.
func (s *Service) BatchDeleteMembers(ctx context.Context, t tenant.Tenant, ref string, raw []string) (BatchResult, error) {
	ref, err := setRefForRead(ref)
	if err != nil {
		return BatchResult{}, err
	}
	if _, err := s.get(ctx, t, ref); err != nil {
		return BatchResult{}, err
	}
	addresses, requested, err := normalizeMemberBatch(raw)
	if err != nil {
		return BatchResult{}, err
	}
	deleted, err := s.store.DeleteRecipientSetMembers(ctx, db.DeleteRecipientSetMembersParams{
		TenantID: t.ID, SetRef: ref, EmailAddresses: addresses,
	})
	if err != nil {
		return BatchResult{}, fmt.Errorf("recipientset: delete members: %w", err)
	}
	return BatchResult{Requested: requested, Normalized: len(addresses), Deleted: len(deleted), Missing: len(addresses) - len(deleted)}, nil
}

// addMembers runs one member-add transaction, holding the workspace while it checks limits.
func (s *Service) addMembers(ctx context.Context, t tenant.Tenant, ref string, addresses []string, rejectExisting bool) (db.RecipientSet, []db.RecipientSetMember, error) {
	var (
		set   db.RecipientSet
		added []db.RecipientSetMember
	)
	err := s.tx.RunInTx(ctx, func(q writeQueries) error {
		var err error
		set, added, err = addMembersInTx(ctx, q, t.ID, ref, addresses, rejectExisting)
		return err
	})
	if err != nil {
		return db.RecipientSet{}, nil, err
	}
	return set, added, nil
}

// addMembersInTx adds the addresses that are new. The workspace lock keeps two adds from both
// passing the member limits, and the insert's own conflict handling keeps a duplicate from
// failing the batch.
func addMembersInTx(ctx context.Context, q writeQueries, tenantID uuid.UUID, ref string, addresses []string, rejectExisting bool) (db.RecipientSet, []db.RecipientSetMember, error) {
	if err := lockWorkspace(ctx, q, tenantID); err != nil {
		return db.RecipientSet{}, nil, err
	}
	set, err := q.GetRecipientSetByRef(ctx, db.GetRecipientSetByRefParams{TenantID: tenantID, SetRef: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.RecipientSet{}, nil, ErrNotFound
	}
	if err != nil {
		return db.RecipientSet{}, nil, fmt.Errorf("recipientset: read for member add: %w", err)
	}
	existing, err := q.ListExistingRecipientSetMembers(ctx, db.ListExistingRecipientSetMembersParams{
		RecipientSetID: set.ID, EmailAddresses: addresses,
	})
	if err != nil {
		return db.RecipientSet{}, nil, fmt.Errorf("recipientset: list existing members: %w", err)
	}
	if rejectExisting && len(existing) > 0 {
		return db.RecipientSet{}, nil, ErrMemberExists
	}
	if newCount := int64(len(addresses) - len(existing)); newCount > 0 {
		if err := checkMemberQuota(ctx, q, tenantID, set.ID, newCount); err != nil {
			return db.RecipientSet{}, nil, err
		}
	}
	created, err := q.AddRecipientSetMembers(ctx, db.AddRecipientSetMembersParams{
		RecipientSetID: set.ID, EmailAddresses: addresses,
	})
	if err != nil {
		return db.RecipientSet{}, nil, fmt.Errorf("recipientset: insert members: %w", err)
	}
	if rejectExisting && len(created) == 0 {
		return db.RecipientSet{}, nil, ErrMemberExists
	}
	return set, created, nil
}
