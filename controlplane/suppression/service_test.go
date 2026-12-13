// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"context"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

func TestNormalizeAddress(t *testing.T) {
	tests := []struct {
		name             string
		value            string
		wantAddress      string
		wantCanonical    string
		wantErr          bool
		wantErrSubstring string
	}{
		{
			name:          "gmail dot and subaddress collapse",
			value:         "John.Doe+promo@Gmail.com",
			wantAddress:   "john.doe+promo@gmail.com",
			wantCanonical: "johndoe@gmail.com",
		},
		{
			name:          "googlemail alias",
			value:         "john.doe@googlemail.com",
			wantAddress:   "john.doe@googlemail.com",
			wantCanonical: "johndoe@gmail.com",
		},
		{
			name:          "yahoo hyphen subaddress",
			value:         "john-doe@yahoo.com",
			wantAddress:   "john-doe@yahoo.com",
			wantCanonical: "john@yahoo.com",
		},
		{
			name:          "generic domain preserves dots",
			value:         "John.Doe+tag@Example.com",
			wantAddress:   "john.doe+tag@example.com",
			wantCanonical: "john.doe+tag@example.com",
		},
		{
			name:          "quoted local part preserved",
			value:         `"Bruce 'The Hulk' Banner"@avengers.com`,
			wantAddress:   `"bruce 'the hulk' banner"@avengers.com`,
			wantCanonical: `"bruce 'the hulk' banner"@avengers.com`,
		},
		{
			name:             "display name rejected",
			value:            "Bruce Banner <hulk@avengers.com>",
			wantErr:          true,
			wantErrSubstring: "parse address",
		},
		{
			name:             "blank rejected",
			value:            "   ",
			wantErr:          true,
			wantErrSubstring: "email_address is required",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			address, err := normalizeAddress(test.value)
			if test.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), test.wantErrSubstring)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.wantAddress, address.Address)
			assert.Equal(t, test.wantCanonical, address.Canonical)
		})
	}
}

func TestNormalizeTenantReason(t *testing.T) {
	blank := "  "
	unsubscribe := " unsubscribe "
	bounce := "bounce"
	invalid := "complaint"

	reason, err := normalizeTenantReason(nil)
	require.NoError(t, err)
	assert.Nil(t, reason)

	reason, err = normalizeTenantReason(&blank)
	require.NoError(t, err)
	assert.Nil(t, reason, "a blank reason clears the value")

	reason, err = normalizeTenantReason(&unsubscribe)
	require.NoError(t, err)
	require.NotNil(t, reason)
	assert.Equal(t, "unsubscribe", *reason)

	reason, err = normalizeTenantReason(&bounce)
	require.NoError(t, err)
	require.NotNil(t, reason)
	assert.Equal(t, "bounce", *reason)

	_, err = normalizeTenantReason(&invalid)
	assert.EqualError(t, err, "reason must be 'unsubscribe' or 'bounce'")
}

func TestNormalizeGlobalReason(t *testing.T) {
	hardBounce := " hard_bounce "
	spamComplaint := "spam_complaint"
	policyViolation := "policy_violation"
	invalid := "bounce"

	reason, err := normalizeGlobalReason(nil)
	require.NoError(t, err)
	assert.Nil(t, reason)

	reason, err = normalizeGlobalReason(&hardBounce)
	require.NoError(t, err)
	require.NotNil(t, reason)
	assert.Equal(t, "hard_bounce", *reason)

	reason, err = normalizeGlobalReason(&spamComplaint)
	require.NoError(t, err)
	require.NotNil(t, reason)
	assert.Equal(t, "spam_complaint", *reason)

	reason, err = normalizeGlobalReason(&policyViolation)
	require.NoError(t, err)
	require.NotNil(t, reason)
	assert.Equal(t, "policy_violation", *reason)

	_, err = normalizeGlobalReason(&invalid)
	assert.EqualError(t, err, "reason must be 'hard_bounce', 'spam_complaint', or 'policy_violation'")
}

func TestCreateTenantNormalizesAddressAndReason(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}
	reason := "  bounce "
	store.createTenantRow = db.TenantSuppressionList{
		TenantID: workspace.ID, EmailAddress: "john.doe+promo@gmail.com",
		CanonicalEmailAddress: "johndoe@gmail.com", Reason: &reason,
	}

	row, err := svc.CreateTenant(context.Background(), workspace, "John.Doe+promo@Gmail.com", &reason)
	require.NoError(t, err)
	require.NotNil(t, store.createTenantParams)
	assert.Equal(t, workspace.ID, store.createTenantParams.TenantID)
	assert.Equal(t, "john.doe+promo@gmail.com", store.createTenantParams.EmailAddress)
	assert.Equal(t, "johndoe@gmail.com", store.createTenantParams.CanonicalEmailAddress)
	require.NotNil(t, store.createTenantParams.Reason)
	assert.Equal(t, "bounce", *store.createTenantParams.Reason)
	assert.Equal(t, workspace.ID, row.TenantID)
}

func TestCreateTenantRejectsExistingSuppression(t *testing.T) {
	store := newFakeStore()
	store.tenantErr = nil
	svc := newTestService(t, store)

	_, err := svc.CreateTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test", nil)
	require.ErrorIs(t, err, ErrAlreadyExists)
	assert.Nil(t, store.createTenantParams, "an existing suppression is not overwritten")
}

func TestCreateTenantRejectsDuplicateFromRace(t *testing.T) {
	store := newFakeStore()
	store.createTenantErr = &pgconn.PgError{Code: "23505"}
	svc := newTestService(t, store)

	_, err := svc.CreateTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test", nil)
	require.ErrorIs(t, err, ErrAlreadyExists)
}

func TestCreateTenantEnforcesManualQuota(t *testing.T) {
	store := newFakeStore()
	store.quotas = db.GetEffectiveTenantQuotasRow{MaxManualTenantSuppressions: 2}
	store.usage = db.GetTenantQuotaUsageRow{ManualTenantSuppressions: 2}
	svc := newTestService(t, store)

	_, err := svc.CreateTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test", nil)
	require.ErrorIs(t, err, ErrQuotaExceeded)
	assert.Nil(t, store.createTenantParams, "a suppression over quota is not inserted")
}

func TestCreateTenantAllowsUnlimitedQuota(t *testing.T) {
	store := newFakeStore()
	store.quotas = db.GetEffectiveTenantQuotasRow{MaxManualTenantSuppressions: -1}
	store.usage = db.GetTenantQuotaUsageRow{ManualTenantSuppressions: 10_000}
	svc := newTestService(t, store)

	_, err := svc.CreateTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test", nil)
	require.NoError(t, err)
}

func TestGetTenantMapsNoRowsToNotFound(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store)

	_, err := svc.GetTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestTenantOperationsUseTheWorkspaceAndCanonicalAddress(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}

	_, err := svc.GetTenant(context.Background(), workspace, "John.Doe+promo@Gmail.com")
	require.ErrorIs(t, err, ErrNotFound)
	require.Len(t, store.getTenantParams, 1)
	assert.Equal(t, workspace.ID, store.getTenantParams[0].TenantID)
	assert.Equal(t, "johndoe@gmail.com", store.getTenantParams[0].CanonicalEmailAddress)
}

func TestUpdateTenantMapsNoRowsToNotFound(t *testing.T) {
	svc := newTestService(t, newFakeStore())

	_, err := svc.UpdateTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test", nil)
	require.ErrorIs(t, err, ErrNotFound)
}

func TestDeleteTenantMapsNoRowsToNotFound(t *testing.T) {
	svc := newTestService(t, newFakeStore())

	err := svc.DeleteTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestUpdateTenantRejectsSystemManaged(t *testing.T) {
	source := "one_click_unsubscribe"
	store := newFakeStore()
	store.tenantErr = nil
	store.tenantRow = db.TenantSuppressionList{Source: &source}
	svc := newTestService(t, store)

	_, err := svc.UpdateTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test", nil)
	require.ErrorIs(t, err, ErrSystemManaged)
	assert.Nil(t, store.updateTenantParams)
}

func TestDeleteTenantRejectsSystemManaged(t *testing.T) {
	source := "hard_bounce"
	store := newFakeStore()
	store.tenantErr = nil
	store.tenantRow = db.TenantSuppressionList{Source: &source}
	svc := newTestService(t, store)

	err := svc.DeleteTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test")
	require.ErrorIs(t, err, ErrSystemManaged)
	assert.Nil(t, store.deleteTenantParams)
}

func TestUpdateTenantMapsLostRaceToSystemManagedChanged(t *testing.T) {
	store := newFakeStore()
	store.tenantErr = nil
	store.updateTenantErr = pgx.ErrNoRows
	svc := newTestService(t, store)

	_, err := svc.UpdateTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test", nil)
	assert.ErrorIs(t, err, ErrSystemManagedChanged)
}

func TestUpdateTenantClearsReason(t *testing.T) {
	reason := "bounce"
	store := newFakeStore()
	store.tenantErr = nil
	store.tenantRow = db.TenantSuppressionList{Reason: &reason}
	store.updateTenantRow = db.TenantSuppressionList{}
	svc := newTestService(t, store)

	_, err := svc.UpdateTenant(context.Background(), tenant.Tenant{ID: uuid.New()}, "user@example.test", nil)
	require.NoError(t, err)
	require.NotNil(t, store.updateTenantParams)
	assert.Nil(t, store.updateTenantParams.Reason)
}

func TestPathAddressErrorsAreBadRequests(t *testing.T) {
	svc := newTestService(t, newFakeStore())
	workspace := tenant.Tenant{ID: uuid.New()}

	_, err := svc.GetTenant(context.Background(), workspace, "not an address")
	require.ErrorIs(t, err, ErrInvalidAddress)

	err = svc.DeleteGlobal(context.Background(), "not an address")
	require.ErrorIs(t, err, ErrInvalidAddress)
}

func TestCreateGlobalNormalizes(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store)
	reason := " hard_bounce "

	_, err := svc.CreateGlobal(context.Background(), "John.Doe+promo@Gmail.com", &reason)
	require.NoError(t, err)
	require.NotNil(t, store.createGlobalParams)
	assert.Equal(t, "john.doe+promo@gmail.com", store.createGlobalParams.EmailAddress)
	assert.Equal(t, "johndoe@gmail.com", store.createGlobalParams.CanonicalEmailAddress)
	require.NotNil(t, store.createGlobalParams.Reason)
	assert.Equal(t, "hard_bounce", *store.createGlobalParams.Reason)
}

func TestCreateGlobalMapsUniqueViolationToExists(t *testing.T) {
	store := newFakeStore()
	store.createGlobalErr = &pgconn.PgError{Code: "23505"}
	svc := newTestService(t, store)

	_, err := svc.CreateGlobal(context.Background(), "user@example.test", nil)
	assert.ErrorIs(t, err, ErrGlobalExists)
}

func TestGetGlobalMapsNoRowsToNotFound(t *testing.T) {
	svc := newTestService(t, newFakeStore())

	_, err := svc.GetGlobal(context.Background(), "user@example.test")
	require.ErrorIs(t, err, ErrGlobalNotFound)
}

func TestUpdateGlobalMapsNoRowsToNotFound(t *testing.T) {
	store := newFakeStore()
	store.updateGlobalErr = pgx.ErrNoRows
	svc := newTestService(t, store)

	_, err := svc.UpdateGlobal(context.Background(), "user@example.test", nil)
	require.ErrorIs(t, err, ErrGlobalNotFound)
}

func TestDeleteGlobalMapsNoRowsToNotFound(t *testing.T) {
	store := newFakeStore()
	store.deleteGlobalErr = pgx.ErrNoRows
	svc := newTestService(t, store)

	err := svc.DeleteGlobal(context.Background(), "user@example.test")
	require.ErrorIs(t, err, ErrGlobalNotFound)
}

func TestGlobalOperationsNeverTouchTenantRows(t *testing.T) {
	reason := "policy_violation"
	store := newFakeStore()
	store.createGlobalRow = db.GlobalSuppressionList{EmailAddress: "user@example.test", Reason: &reason}
	store.globalErr = nil
	store.globalRow = store.createGlobalRow
	store.updateGlobalRow = store.createGlobalRow
	svc := newTestService(t, store)
	ctx := context.Background()

	_, err := svc.CreateGlobal(ctx, "user@example.test", &reason)
	require.NoError(t, err)
	_, err = svc.GetGlobal(ctx, "user@example.test")
	require.NoError(t, err)
	_, err = svc.UpdateGlobal(ctx, "user@example.test", &reason)
	require.NoError(t, err)
	_, err = svc.ListGlobal(ctx, apiPage())
	require.NoError(t, err)
	require.NoError(t, svc.DeleteGlobal(ctx, "user@example.test"))

	assert.Zero(t, store.tenantCalls, "a global suppression is not a workspace's row")
}

func TestTenantOperationsNeverTouchGlobalRows(t *testing.T) {
	reason := "bounce"
	store := newFakeStore()
	svc := newTestService(t, store)
	ctx := context.Background()
	workspace := tenant.Tenant{ID: uuid.New()}

	_, err := svc.CreateTenant(ctx, workspace, "user@example.test", nil)
	require.NoError(t, err)
	row := db.TenantSuppressionList{
		TenantID: workspace.ID, EmailAddress: "user@example.test",
		CanonicalEmailAddress: "user@example.test", Reason: &reason,
	}
	store.tenantErr, store.tenantRow = nil, row
	store.updateTenantRow = row
	store.listTenantRows = []db.TenantSuppressionList{row}

	_, err = svc.GetTenant(ctx, workspace, "user@example.test")
	require.NoError(t, err)
	_, err = svc.UpdateTenant(ctx, workspace, "user@example.test", nil)
	require.NoError(t, err)
	_, err = svc.ListTenant(ctx, workspace, Filter{}, apiPage())
	require.NoError(t, err)
	require.NoError(t, svc.DeleteTenant(ctx, workspace, "user@example.test"))

	assert.Zero(t, store.globalCalls, "a workspace suppression cannot hide or alter a global row")
}

func TestMappingStatuses(t *testing.T) {
	want := map[error]struct {
		status int
		code   string
	}{
		ErrInvalidAddress:       {400, "invalid_request"},
		ErrInvalidSearch:        {400, "invalid_request"},
		ErrNotFound:             {404, "suppression_not_found"},
		ErrGlobalNotFound:       {404, "global_suppression_not_found"},
		ErrAlreadyExists:        {409, "suppression_already_exists"},
		ErrGlobalExists:         {409, "global_suppression_exists"},
		ErrSystemManaged:        {409, "suppression_system_managed"},
		ErrSystemManagedChanged: {409, "suppression_system_managed"},
		ErrQuotaExceeded:        {429, "tenant_suppression_quota_exceeded"},
	}
	require.Len(t, Errors, len(want))
	for _, mapping := range Errors {
		expected, ok := want[mapping.Err]
		require.True(t, ok, "unexpected mapping for %v", mapping.Err)
		assert.Equal(t, expected.status, mapping.Status)
		assert.Equal(t, expected.code, mapping.Code)
	}
}
