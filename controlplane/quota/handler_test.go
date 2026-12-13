// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"context"
	"log/slog"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

func newTestHandler(t *testing.T, store *fakeStore, q *fakeQuerier) *Handler {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return NewHandler(newTestService(t, store, q), errs)
}

func TestGetTenantQuotasUsesResolvedTenant(t *testing.T) {
	tenantID := uuid.New()
	store := &fakeStore{
		effective: db.GetEffectiveTenantQuotasRow{ProfileRef: "standard", MaxDomains: 2},
		usage:     db.GetTenantQuotaUsageRow{Domains: 3},
	}
	handler := newTestHandler(t, store, &fakeQuerier{})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: tenantID, Slug: "acme"})

	res, err := handler.GetTenantQuotas(ctx, gen.GetTenantQuotasParams{})

	require.NoError(t, err)
	got, ok := res.(*gen.TenantQuotaHeaders)
	require.True(t, ok)
	assert.Equal(t, tenantID, got.Response.TenantID)
	assert.Equal(t, "acme", got.Response.TenantSlug)
	assert.EqualValues(t, 3, got.Response.Usage.Domains)
	assert.True(t, got.Response.OverLimit["max_domains"])
}

func TestListProfilesMapsPage(t *testing.T) {
	profileID := uuid.New()
	store := &fakeStore{listRows: []db.ListLimitProfilesRow{{
		ProfileID: profileID, ProfileRef: "standard", DisplayName: "Standard", IsActive: true, MaxDomains: -1,
	}}}
	handler := newTestHandler(t, store, &fakeQuerier{})

	res, err := handler.ListTenantGuardrailProfiles(context.Background(), gen.ListTenantGuardrailProfilesParams{})

	require.NoError(t, err)
	got, ok := res.(*gen.ListTenantGuardrailProfilesOKHeaders)
	require.True(t, ok)
	require.Len(t, got.Response, 1)
	assert.Equal(t, profileID, got.Response[0].ID)
	assert.Equal(t, "standard", got.Response[0].ProfileRef)
	domains, ok := got.Response[0].Limits.MaxDomains.Get()
	require.True(t, ok)
	assert.EqualValues(t, -1, domains)
}

func TestCreateProfileRejectsRemovedLimitField(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{}, &fakeQuerier{})
	req := &gen.TenantGuardrailProfileRequest{
		ProfileRef: "standard", DisplayName: "Standard",
		Limits: gen.NewOptQuotaValues(gen.QuotaValues{MtaRspamdScanningEnabled: gen.NewOptBool(true)}),
	}

	res, err := handler.CreateTenantGuardrailProfile(context.Background(), req)

	require.NoError(t, err)
	got, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok)
	assert.Equal(t, "validation_failed", got.Response.Code)
}

func TestPutOverridesMapsStoredValues(t *testing.T) {
	tenantID := uuid.New()
	store := &fakeStore{tenantRow: db.Tenant{ID: tenantID, Slug: "acme"}}
	q := &fakeQuerier{overrideRow: db.TenantLimitOverride{MaxDomains: int32p(5)}}
	handler := newTestHandler(t, store, q)

	res, err := handler.PutTenantGuardrailOverrides(context.Background(), &gen.QuotaValues{MaxDomains: optLimit(5)},
		gen.PutTenantGuardrailOverridesParams{Slug: gen.TenantSlug("acme")})

	require.NoError(t, err)
	got, ok := res.(*gen.TenantGuardrailOverridesHeaders)
	require.True(t, ok)
	assert.Equal(t, tenantID, got.Response.TenantID)
	domains, ok := got.Response.Overrides.MaxDomains.Get()
	require.True(t, ok)
	assert.EqualValues(t, 5, domains)
}

func TestPutOverridesRecordsWhoSetTheSpamScanFeature(t *testing.T) {
	tenantID, userID := uuid.New(), uuid.New()
	store := &fakeStore{tenantRow: db.Tenant{ID: tenantID, Slug: "acme"}}
	q := &fakeQuerier{store: store}
	handler := newTestHandler(t, store, q)
	ctx := identity.WithPrincipal(context.Background(), identity.Principal{Kind: identity.Human, UserID: userID})

	res, err := handler.PutTenantGuardrailOverrides(ctx, &gen.QuotaValues{MtaRspamdScanningEnabled: gen.NewOptBool(true)},
		gen.PutTenantGuardrailOverridesParams{Slug: gen.TenantSlug("acme")})

	require.NoError(t, err)
	got, ok := res.(*gen.TenantGuardrailOverridesHeaders)
	require.True(t, ok)
	enabled, ok := got.Response.Overrides.MtaRspamdScanningEnabled.Get()
	require.True(t, ok)
	assert.True(t, enabled)
	require.NotNil(t, q.featureArgs)
	assert.Equal(t, "human:"+userID.String(), q.featureArgs.UpdatedBy)
}
