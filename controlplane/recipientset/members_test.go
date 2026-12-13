// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"context"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

func TestAddMemberRejectsAnInvalidAddress(t *testing.T) {
	svc := newTestService(t, &fakeStore{})
	_, _, err := svc.AddMember(context.Background(), tenant.Tenant{ID: uuid.New()}, "priority", "not an address")
	require.Error(t, err)
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
}

func TestAddMemberTreatsAnUnusableReferenceAsNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{})
	_, _, err := svc.AddMember(context.Background(), tenant.Tenant{ID: uuid.New()}, "!bad", "user@example.com")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestAddMembersInTxRefusesAnAddressTheSetHolds(t *testing.T) {
	q := &fakeWrite{
		set:      db.RecipientSet{ID: uuid.New(), SetRef: "priority"},
		existing: []string{"user@example.com"},
	}
	_, _, err := addMembersInTx(context.Background(), q, uuid.New(), "priority", []string{"user@example.com"}, true)
	require.ErrorIs(t, err, ErrMemberExists)
	assert.Nil(t, q.addParams, "a single add inserts nothing when the address is already there")
}

func TestAddMembersInTxRefusesARepeatedSingleAddOnInsert(t *testing.T) {
	q := &fakeWrite{
		set:    db.RecipientSet{ID: uuid.New(), SetRef: "priority"},
		quotas: db.GetEffectiveTenantQuotasRow{MaxRecipientSetMembers: -1, MaxRecipientSetMembersPerSet: -1},
	}
	_, _, err := addMembersInTx(context.Background(), q, uuid.New(), "priority", []string{"user@example.com"}, true)
	require.ErrorIs(t, err, ErrMemberExists, "the insert's conflict handling is authoritative")
}

// TestAddMembersInTxChecksTheWorkspaceMemberLimit carries mxRaven's
// TestTenantQuotaEnforcerChecksRecipientSetMemberLimits: the workspace total is checked first.
func TestAddMembersInTxChecksTheWorkspaceMemberLimit(t *testing.T) {
	q := &fakeWrite{
		set:    db.RecipientSet{ID: uuid.New(), SetRef: "priority"},
		quotas: db.GetEffectiveTenantQuotasRow{MaxRecipientSetMembers: 5, MaxRecipientSetMembersPerSet: -1},
		usage:  db.GetTenantQuotaUsageRow{RecipientSetMembers: 4},
	}
	_, _, err := addMembersInTx(context.Background(), q, uuid.New(), "priority", []string{"a@example.com", "b@example.com"}, false)
	require.ErrorIs(t, err, ErrMemberQuotaExceeded)
	assert.Nil(t, q.addParams)
}

// TestAddMembersInTxChecksThePerSetLimit carries the per-set half of mxRaven's
// TestTenantQuotaEnforcerChecksRecipientSetMemberLimits.
func TestAddMembersInTxChecksThePerSetLimit(t *testing.T) {
	q := &fakeWrite{
		set:    db.RecipientSet{ID: uuid.New(), SetRef: "priority"},
		quotas: db.GetEffectiveTenantQuotasRow{MaxRecipientSetMembers: -1, MaxRecipientSetMembersPerSet: 2},
		member: 2,
	}
	_, _, err := addMembersInTx(context.Background(), q, uuid.New(), "priority", []string{"a@example.com"}, false)
	require.ErrorIs(t, err, ErrMemberQuotaExceeded)
	assert.Nil(t, q.addParams)
}

func TestAddMembersInTxChargesOnlyTheNewAddresses(t *testing.T) {
	setID := uuid.New()
	q := &fakeWrite{
		set:      db.RecipientSet{ID: setID, SetRef: "priority"},
		existing: []string{"a@example.com"},
		quotas:   db.GetEffectiveTenantQuotasRow{MaxRecipientSetMembers: 10, MaxRecipientSetMembersPerSet: 10},
		usage:    db.GetTenantQuotaUsageRow{RecipientSetMembers: 9},
		member:   1,
		added:    []db.RecipientSetMember{{RecipientSetID: setID, EmailAddress: "b@example.com"}},
	}
	set, added, err := addMembersInTx(context.Background(), q, uuid.New(), "priority", []string{"a@example.com", "b@example.com"}, false)
	require.NoError(t, err)
	assert.Equal(t, "priority", set.SetRef)
	require.Len(t, added, 1, "only the address that was not there is added")
	require.NotNil(t, q.addParams)
	assert.Equal(t, []string{"a@example.com", "b@example.com"}, q.addParams.EmailAddresses,
		"the insert dedupes through its own conflict handling")
}

func TestAddMembersInTxOnAMissingSetIsNotFound(t *testing.T) {
	q := &fakeWrite{setErr: pgx.ErrNoRows}
	_, _, err := addMembersInTx(context.Background(), q, uuid.New(), "priority", []string{"a@example.com"}, false)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestBatchAddReportsNormalizedAndExistingCounts(t *testing.T) {
	setID := uuid.New()
	q := &fakeWrite{
		set:    db.RecipientSet{ID: setID, SetRef: "priority"},
		quotas: db.GetEffectiveTenantQuotasRow{MaxRecipientSetMembers: -1, MaxRecipientSetMembersPerSet: -1},
		added:  []db.RecipientSetMember{{RecipientSetID: setID, EmailAddress: "b@example.com"}},
	}
	svc := newWriteService(t, &fakeStore{}, q)
	result, err := svc.BatchAddMembers(context.Background(), tenant.Tenant{ID: uuid.New()}, "priority",
		[]string{"A@example.com", "a@example.com", "b@example.com"})
	require.NoError(t, err)
	assert.Equal(t, BatchResult{Requested: 3, Normalized: 2, Added: 1, Existing: 1}, result)
	require.NotNil(t, q.addParams)
	assert.Equal(t, []string{"a@example.com", "b@example.com"}, q.addParams.EmailAddresses)
}

func TestBatchDeleteReportsMissingAddresses(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	store := &fakeStore{
		set:         db.RecipientSet{ID: uuid.New(), TenantID: workspace.ID, SetRef: "priority"},
		deletedRows: []db.RecipientSetMember{{EmailAddress: "a@example.com"}},
	}
	svc := newTestService(t, store)

	result, err := svc.BatchDeleteMembers(context.Background(), workspace, "priority",
		[]string{"A@example.com", "gone@example.com"})
	require.NoError(t, err)
	assert.Equal(t, BatchResult{Requested: 2, Normalized: 2, Deleted: 1, Missing: 1}, result)
	require.Len(t, store.deleteMembersParams, 1)
	assert.Equal(t, []string{"a@example.com", "gone@example.com"}, store.deleteMembersParams[0].EmailAddresses)
}

func TestBatchDeleteOnAMissingSetIsNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{setErr: pgx.ErrNoRows})
	_, err := svc.BatchDeleteMembers(context.Background(), tenant.Tenant{ID: uuid.New()}, "priority", []string{"a@example.com"})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestBatchDeleteRejectsAnInvalidAddressOnAnExistingSet(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	svc := newTestService(t, &fakeStore{set: db.RecipientSet{ID: uuid.New(), TenantID: workspace.ID, SetRef: "priority"}})
	_, err := svc.BatchDeleteMembers(context.Background(), workspace, "priority", []string{"not an address"})
	require.Error(t, err)
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
}

func TestDeleteMemberTreatsAnUnusableAddressAsNotFound(t *testing.T) {
	svc := newTestService(t, &fakeStore{})
	err := svc.DeleteMember(context.Background(), tenant.Tenant{ID: uuid.New()}, "priority", "not an address")
	require.ErrorIs(t, err, ErrMemberNotFound)
}

func TestDeleteMemberMapsNoRowsToNotFound(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	store := &fakeStore{deleteMemberErr: pgx.ErrNoRows}
	svc := newTestService(t, store)
	err := svc.DeleteMember(context.Background(), workspace, "priority", "User@Example.com")
	require.ErrorIs(t, err, ErrMemberNotFound)
	assert.Equal(t, "user@example.com", store.deleteMemberParams.EmailAddress)
	assert.Equal(t, workspace.ID, store.deleteMemberParams.TenantID)
}
