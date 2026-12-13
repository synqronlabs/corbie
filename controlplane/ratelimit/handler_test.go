// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"context"
	"log/slog"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/mail/mailfacts"
	db "corbie.sh/store/postgres/gen"
)

// newTestHandler builds the Handler with this resource's error table and the workspace's, the way
// the server joins them.
func newTestHandler(t *testing.T, store Store) *Handler {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors, tenant.Errors)
	require.NoError(t, err)
	return NewHandler(newTestService(t, store), errs)
}

// Handler serves the operations this package owns; a signature drift from the contract fails here
// rather than at server composition.
var _ interface {
	GetGlobalMTARateLimitOverride(context.Context) (gen.GetGlobalMTARateLimitOverrideRes, error)
	PutGlobalMTARateLimitOverride(context.Context, *gen.MTARateLimitPolicy) (gen.PutGlobalMTARateLimitOverrideRes, error)
	DeleteGlobalMTARateLimitOverride(context.Context) (gen.DeleteGlobalMTARateLimitOverrideRes, error)
	GetTenantMTARateLimitOverride(context.Context, gen.GetTenantMTARateLimitOverrideParams) (gen.GetTenantMTARateLimitOverrideRes, error)
	PutTenantMTARateLimitOverride(context.Context, *gen.MTARateLimitPolicy, gen.PutTenantMTARateLimitOverrideParams) (gen.PutTenantMTARateLimitOverrideRes, error)
	DeleteTenantMTARateLimitOverride(context.Context, gen.DeleteTenantMTARateLimitOverrideParams) (gen.DeleteTenantMTARateLimitOverrideRes, error)
	GetListenerMTARateLimitOverride(context.Context, gen.GetListenerMTARateLimitOverrideParams) (gen.GetListenerMTARateLimitOverrideRes, error)
	PutListenerMTARateLimitOverride(context.Context, *gen.MTARateLimitPolicy, gen.PutListenerMTARateLimitOverrideParams) (gen.PutListenerMTARateLimitOverrideRes, error)
	DeleteListenerMTARateLimitOverride(context.Context, gen.DeleteListenerMTARateLimitOverrideParams) (gen.DeleteListenerMTARateLimitOverrideRes, error)
	ListControlPlaneOperationRateLimits(context.Context) (gen.ListControlPlaneOperationRateLimitsRes, error)
	GetControlPlaneOperationRateLimit(context.Context, gen.GetControlPlaneOperationRateLimitParams) (gen.GetControlPlaneOperationRateLimitRes, error)
	PutControlPlaneOperationRateLimit(context.Context, *gen.ControlPlaneRateLimitPolicy, gen.PutControlPlaneOperationRateLimitParams) (gen.PutControlPlaneOperationRateLimitRes, error)
	DeleteControlPlaneOperationRateLimit(context.Context, gen.DeleteControlPlaneOperationRateLimitParams) (gen.DeleteControlPlaneOperationRateLimitRes, error)
	GetTenantControlPlaneOperationRateLimit(context.Context, gen.GetTenantControlPlaneOperationRateLimitParams) (gen.GetTenantControlPlaneOperationRateLimitRes, error)
	PutTenantControlPlaneOperationRateLimit(context.Context, *gen.ControlPlaneRateLimitPolicy, gen.PutTenantControlPlaneOperationRateLimitParams) (gen.PutTenantControlPlaneOperationRateLimitRes, error)
	DeleteTenantControlPlaneOperationRateLimit(context.Context, gen.DeleteTenantControlPlaneOperationRateLimitParams) (gen.DeleteTenantControlPlaneOperationRateLimitRes, error)
} = (*Handler)(nil)

func TestGetGlobalMTARateLimitOverrideReportsANullOverride(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{globalErr: pgx.ErrNoRows})

	res, err := handler.GetGlobalMTARateLimitOverride(context.Background())
	require.NoError(t, err)
	headers, ok := res.(*gen.MTARateLimitOverrideHeaders)
	require.True(t, ok)
	assert.True(t, headers.Response.Override.IsNull())
	assert.Equal(t, gen.MTARateLimitOverrideScopeGlobal, headers.Response.Scope)
	assert.Equal(t, gen.MTARateLimitOverrideEffectiveSourceDefault, headers.Response.EffectiveSource)
}

func TestGetControlPlaneOperationRateLimitNotFoundMapsToProblem(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{operationErr: pgx.ErrNoRows})

	res, err := handler.GetControlPlaneOperationRateLimit(context.Background(), gen.GetControlPlaneOperationRateLimitParams{
		OperationID: "createDomain",
	})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "control_plane_rate_limit_not_found", notFound.Response.Code)
}

func TestGetTenantControlPlaneOperationRateLimitUnknownWorkspaceMapsToProblem(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{workspaceErr: pgx.ErrNoRows})

	res, err := handler.GetTenantControlPlaneOperationRateLimit(context.Background(), gen.GetTenantControlPlaneOperationRateLimitParams{
		Slug: gen.TenantSlug("acme"), OperationID: "createDomain",
	})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "tenant_not_found", notFound.Response.Code)
}

func TestPutTenantMTARateLimitOverrideWiderMapsToUnprocessable(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{globalErr: pgx.ErrNoRows, quotas: quotaRow(300)})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})
	policy := gen.MTARateLimitPolicy{
		MessageRatePerMinute: 400, RecipientRatePerMinute: 6000, TaskRatePerMinute: 6000,
		Burst: 200, MaxConcurrency: 50,
	}

	res, err := handler.PutTenantMTARateLimitOverride(ctx, &policy, gen.PutTenantMTARateLimitOverrideParams{
		Slug: gen.TenantSlug("acme"),
	})
	require.NoError(t, err)
	unprocessable, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok)
	assert.Equal(t, "mta_rate_limit_not_strict_enough", unprocessable.Response.Code)
}

func TestGetListenerMTARateLimitOverrideNotMTAMapsToUnprocessable(t *testing.T) {
	listenerID := uuid.New()
	handler := newTestHandler(t, &fakeStore{listener: db.Listener{
		ID: listenerID, ListenerType: mailfacts.ListenerSubmission,
	}})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.GetListenerMTARateLimitOverride(ctx, gen.GetListenerMTARateLimitOverrideParams{
		Slug: gen.TenantSlug("acme"), ListenerID: listenerID,
	})
	require.NoError(t, err)
	unprocessable, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok)
	assert.Equal(t, "listener_type_invalid", unprocessable.Response.Code)
}

func TestGetListenerMTARateLimitOverrideNotFoundMapsToProblem(t *testing.T) {
	listenerID := uuid.New()
	handler := newTestHandler(t, &fakeStore{listenerErr: pgx.ErrNoRows})
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.GetListenerMTARateLimitOverride(ctx, gen.GetListenerMTARateLimitOverrideParams{
		Slug: gen.TenantSlug("acme"), ListenerID: listenerID,
	})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "listener_not_found", notFound.Response.Code)
}

func TestDeleteGlobalMTARateLimitOverrideReturnsNoContent(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{})

	res, err := handler.DeleteGlobalMTARateLimitOverride(context.Background())
	require.NoError(t, err)
	_, ok := res.(*gen.DeleteGlobalMTARateLimitOverrideNoContent)
	require.True(t, ok)
}

func TestPutControlPlaneOperationRateLimitPlatformOperationMapsToUnprocessable(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{})
	policy := gen.ControlPlaneRateLimitPolicy{RequestsPerMinute: 1, Burst: 1}

	res, err := handler.PutControlPlaneOperationRateLimit(context.Background(), &policy, gen.PutControlPlaneOperationRateLimitParams{
		OperationID: "getGlobalMTARateLimitOverride",
	})
	require.NoError(t, err)
	unprocessable, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok)
	assert.Equal(t, "operation_not_rate_limitable", unprocessable.Response.Code)
}

func TestGetTenantMTARateLimitOverrideReturnsDefaults(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	handler := newTestHandler(t, &fakeStore{globalErr: pgx.ErrNoRows, tenantErr: pgx.ErrNoRows, quotas: quotaRow(300)})

	res, err := handler.GetTenantMTARateLimitOverride(tenant.WithTenant(context.Background(), workspace), gen.GetTenantMTARateLimitOverrideParams{
		Slug: gen.TenantSlug("acme"),
	})
	require.NoError(t, err)
	headers, ok := res.(*gen.MTARateLimitOverrideHeaders)
	require.True(t, ok)
	assert.Equal(t, gen.MTARateLimitOverrideScopeTenant, headers.Response.Scope)
	assert.Equal(t, gen.MTARateLimitOverrideEffectiveSourceGuardrail, headers.Response.EffectiveSource)
	tenantID, ok := headers.Response.TenantID.Get()
	require.True(t, ok)
	assert.Equal(t, workspace.ID, tenantID)
}
