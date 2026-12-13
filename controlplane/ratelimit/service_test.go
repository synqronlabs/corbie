// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"context"
	"errors"
	"math"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/mail/mailfacts"
	db "corbie.sh/store/postgres/gen"
)

func TestGlobalOverrideReportsTheDefaultWhenAbsent(t *testing.T) {
	store := &fakeStore{globalErr: pgx.ErrNoRows}
	view, err := newTestService(t, store).GlobalOverride(context.Background())
	require.NoError(t, err)

	assert.Equal(t, scopeGlobal, view.Scope)
	assert.Nil(t, view.Override, "an absent override is null in the contract")
	assert.Equal(t, defaultPolicy(), view.Inherited)
	assert.Equal(t, defaultPolicy(), view.Effective)
	assert.Equal(t, sourceDefault, view.Source)
}

func TestGlobalOverrideReportsTheStoredPolicy(t *testing.T) {
	stored := tighter(defaultPolicy(), 300)
	store := &fakeStore{global: db.GlobalMtaRateLimitOverride{
		Singleton: true, MessageRatePerMinute: stored.MessageRatePerMinute,
		RecipientRatePerMinute: stored.RecipientRatePerMinute, TaskRatePerMinute: stored.TaskRatePerMinute,
		Burst: stored.Burst, MaxConcurrency: stored.MaxConcurrency,
	}}
	view, err := newTestService(t, store).GlobalOverride(context.Background())
	require.NoError(t, err)

	require.NotNil(t, view.Override)
	assert.Equal(t, stored, *view.Override)
	assert.Equal(t, defaultPolicy(), view.Inherited)
	assert.Equal(t, stored, view.Effective)
	assert.Equal(t, sourceGlobal, view.Source)
}

func TestSetGlobalOverrideStoresThePolicy(t *testing.T) {
	store := &fakeStore{}
	policy := tighter(defaultPolicy(), 300)

	view, err := newTestService(t, store).SetGlobalOverride(context.Background(), policy)
	require.NoError(t, err)

	require.NotNil(t, store.upsertGlobalParams)
	assert.Equal(t, policy.MessageRatePerMinute, store.upsertGlobalParams.MessageRatePerMinute)
	require.NotNil(t, view.Override)
	assert.Equal(t, policy, *view.Override)
	assert.Equal(t, sourceGlobal, view.Source)
}

func TestTenantOverrideInheritsTheGuardrail(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	store := &fakeStore{globalErr: pgx.ErrNoRows, tenantErr: pgx.ErrNoRows, quotas: quotaRow(300)}

	view, err := newTestService(t, store).TenantOverride(context.Background(), workspace)
	require.NoError(t, err)

	want := tighter(defaultPolicy(), 300)
	assert.Nil(t, view.Override)
	assert.Equal(t, workspace.ID, view.TenantID)
	assert.Equal(t, want, view.Inherited)
	assert.Equal(t, want, view.Effective)
	assert.Equal(t, sourceGuardrail, view.Source)
}

func TestTenantOverrideKeepsTheGlobalSourceWhenTheGuardrailDoesNotTighten(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	global := tighter(defaultPolicy(), 400)
	store := &fakeStore{
		global: db.GlobalMtaRateLimitOverride{
			Singleton: true, MessageRatePerMinute: global.MessageRatePerMinute,
			RecipientRatePerMinute: global.RecipientRatePerMinute, TaskRatePerMinute: global.TaskRatePerMinute,
			Burst: global.Burst, MaxConcurrency: global.MaxConcurrency,
		},
		tenantErr: pgx.ErrNoRows,
		quotas:    quotaRow(600),
	}

	view, err := newTestService(t, store).TenantOverride(context.Background(), workspace)
	require.NoError(t, err)

	assert.Equal(t, global, view.Inherited)
	assert.Equal(t, global, view.Effective)
	assert.Equal(t, sourceGlobal, view.Source)
}

func TestTenantOverrideSourceIsTheTenantWhenItTightens(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	override := tighter(defaultPolicy(), 200)
	store := &fakeStore{
		globalErr: pgx.ErrNoRows, quotas: quotaRow(300),
		tenantRow: db.TenantMtaRateLimitOverride{
			TenantID: workspace.ID, MessageRatePerMinute: override.MessageRatePerMinute,
			RecipientRatePerMinute: override.RecipientRatePerMinute, TaskRatePerMinute: override.TaskRatePerMinute,
			Burst: override.Burst, MaxConcurrency: override.MaxConcurrency,
		},
	}

	view, err := newTestService(t, store).TenantOverride(context.Background(), workspace)
	require.NoError(t, err)

	require.NotNil(t, view.Override)
	assert.Equal(t, override, *view.Override)
	assert.Equal(t, tighter(defaultPolicy(), 300), view.Inherited)
	assert.Equal(t, override, view.Effective)
	assert.Equal(t, sourceTenant, view.Source)
}

func TestSetTenantOverrideRefusesAWiderPolicy(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	store := &fakeStore{globalErr: pgx.ErrNoRows, quotas: quotaRow(300)}

	_, err := newTestService(t, store).SetTenantOverride(context.Background(), workspace, tighter(defaultPolicy(), 400))
	require.ErrorIs(t, err, ErrMessageRateTooHigh)
	assert.Nil(t, store.upsertTenantParams, "a refused policy is never stored")
}

func TestSetTenantOverrideStoresANarrowerPolicy(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	store := &fakeStore{globalErr: pgx.ErrNoRows, quotas: quotaRow(300)}
	policy := tighter(defaultPolicy(), 100)

	view, err := newTestService(t, store).SetTenantOverride(context.Background(), workspace, policy)
	require.NoError(t, err)

	require.NotNil(t, store.upsertTenantParams)
	assert.Equal(t, workspace.ID, store.upsertTenantParams.TenantID)
	assert.Equal(t, policy.MessageRatePerMinute, store.upsertTenantParams.MessageRatePerMinute)
	require.NotNil(t, view.Override)
	assert.Equal(t, policy, *view.Override)
	assert.Equal(t, tighter(defaultPolicy(), 300), view.Inherited)
	assert.Equal(t, sourceTenant, view.Source)
}

func TestListenerOverrideRejectsAnUnknownListener(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	store := &fakeStore{listenerErr: pgx.ErrNoRows}

	_, err := newTestService(t, store).ListenerOverride(context.Background(), workspace, uuid.New())
	require.ErrorIs(t, err, ErrListenerNotFound)
}

func TestListenerOverrideRejectsANonMTAListener(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	listenerID := uuid.New()
	store := &fakeStore{listener: db.Listener{
		ID: listenerID, TenantID: workspace.ID, ListenerType: mailfacts.ListenerSubmission,
	}}

	_, err := newTestService(t, store).ListenerOverride(context.Background(), workspace, listenerID)
	require.ErrorIs(t, err, ErrListenerNotMTA)
}

func TestListenerOverridePrefersTheTenantPolicy(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	listenerID := uuid.New()
	store := &fakeStore{listener: db.Listener{
		ID: listenerID, TenantID: workspace.ID, ListenerType: mailfacts.ListenerMTA,
	}}
	row := combinedRow()
	row = withTenantPolicy(row, tighter(defaultPolicy(), 250))
	store.combined = row

	view, err := newTestService(t, store).ListenerOverride(context.Background(), workspace, listenerID)
	require.NoError(t, err)

	want := tighter(defaultPolicy(), 250)
	assert.Nil(t, view.Override)
	assert.Equal(t, listenerID, view.ListenerID)
	assert.Equal(t, want, view.Inherited)
	assert.Equal(t, want, view.Effective)
	assert.Equal(t, sourceTenant, view.Source)
}

func TestListenerOverrideSourceIsTheListenerWhenItTightens(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	listenerID := uuid.New()
	store := &fakeStore{listener: db.Listener{
		ID: listenerID, TenantID: workspace.ID, ListenerType: mailfacts.ListenerMTA,
	}}
	row := combinedRow()
	row = withTenantPolicy(row, tighter(defaultPolicy(), 250))
	row = withListenerPolicy(row, tighter(defaultPolicy(), 200))
	store.combined = row

	view, err := newTestService(t, store).ListenerOverride(context.Background(), workspace, listenerID)
	require.NoError(t, err)

	want := tighter(defaultPolicy(), 200)
	require.NotNil(t, view.Override)
	assert.Equal(t, want, *view.Override)
	assert.Equal(t, tighter(defaultPolicy(), 250), view.Inherited)
	assert.Equal(t, want, view.Effective)
	assert.Equal(t, sourceListener, view.Source)
}

func TestSetListenerOverrideRefusesAWiderPolicy(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	listenerID := uuid.New()
	store := &fakeStore{listener: db.Listener{
		ID: listenerID, TenantID: workspace.ID, ListenerType: mailfacts.ListenerMTA,
	}}
	row := combinedRow()
	row = withTenantPolicy(row, tighter(defaultPolicy(), 250))
	store.combined = row

	_, err := newTestService(t, store).SetListenerOverride(
		context.Background(), workspace, listenerID, tighter(defaultPolicy(), 300),
	)
	require.ErrorIs(t, err, ErrMessageRateTooHigh)
	assert.Nil(t, store.upsertListenerParams)
}

func TestSetListenerOverrideStoresANarrowerPolicy(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	listenerID := uuid.New()
	store := &fakeStore{listener: db.Listener{
		ID: listenerID, TenantID: workspace.ID, ListenerType: mailfacts.ListenerMTA,
	}}
	store.combined = combinedRow()
	policy := tighter(defaultPolicy(), 100)

	view, err := newTestService(t, store).SetListenerOverride(context.Background(), workspace, listenerID, policy)
	require.NoError(t, err)

	require.NotNil(t, store.upsertListenerParams)
	assert.Equal(t, listenerID, store.upsertListenerParams.ListenerID)
	assert.Equal(t, workspace.ID, store.upsertListenerParams.TenantID)
	require.NotNil(t, view.Override)
	assert.Equal(t, policy, *view.Override)
	assert.Equal(t, defaultPolicy(), view.Inherited)
	assert.Equal(t, sourceListener, view.Source)
}

func TestSupportsTenantRateLimitsFollowsTheContract(t *testing.T) {
	cases := []struct {
		operationID string
		want        bool
	}{
		{"getTenantMTARateLimitOverride", true},
		{"deleteListenerMTARateLimitOverride", true},
		{"getGlobalMTARateLimitOverride", false},
		{"getControlPlaneOperationRateLimit", false},
		{"", false},
		{" getTenantMTARateLimitOverride", false},
		{"getTenantMTARateLimitOverride ", false},
		{"notAnOperation", false},
	}
	for _, tc := range cases {
		t.Run(tc.operationID, func(t *testing.T) {
			assert.Equal(t, tc.want, supportsTenantRateLimits(tc.operationID))
		})
	}
}

func TestValidatePolicyRejectsNonPositiveValues(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*Policy)
	}{
		{name: "message rate", mutate: func(p *Policy) { p.MessageRatePerMinute = 0 }},
		{name: "recipient rate", mutate: func(p *Policy) { p.RecipientRatePerMinute = -1 }},
		{name: "task rate", mutate: func(p *Policy) { p.TaskRatePerMinute = 0 }},
		{name: "burst", mutate: func(p *Policy) { p.Burst = 0 }},
		{name: "concurrency", mutate: func(p *Policy) { p.MaxConcurrency = -1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy := defaultPolicy()
			tc.mutate(&policy)
			require.Error(t, validatePolicy(policy))
		})
	}
	require.NoError(t, validatePolicy(defaultPolicy()))
}

func TestValidateRequestPolicyRejectsOutOfRangeValues(t *testing.T) {
	cases := []struct {
		name   string
		policy RequestPolicy
	}{
		{name: "zero rate", policy: RequestPolicy{Burst: 1}},
		{name: "negative rate", policy: RequestPolicy{RequestsPerMinute: -1, Burst: 1}},
		{name: "nan rate", policy: RequestPolicy{RequestsPerMinute: math.NaN(), Burst: 1}},
		{name: "infinite rate", policy: RequestPolicy{RequestsPerMinute: math.Inf(1), Burst: 1}},
		{name: "zero burst", policy: RequestPolicy{RequestsPerMinute: 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Error(t, validateRequestPolicy(tc.policy))
		})
	}
	require.NoError(t, validateRequestPolicy(RequestPolicy{RequestsPerMinute: 0.000001, Burst: 1}))
}

func TestListOperationsReturnsTheDefaults(t *testing.T) {
	store := &fakeStore{operations: []db.ControlPlaneOperationRateLimit{
		{OperationID: "getTenantMTARateLimitOverride", RequestsPerMinute: 60, Burst: 10},
		{OperationID: "createDomain", RequestsPerMinute: 30, Burst: 5},
	}}

	operations, err := newTestService(t, store).ListOperations(context.Background())
	require.NoError(t, err)
	require.Len(t, operations, 2)
	assert.Equal(t, "createDomain", operations[1].OperationID)
	assert.Equal(t, 30.0, operations[1].Policy.RequestsPerMinute)
}

func TestOperationNotFound(t *testing.T) {
	store := &fakeStore{operationErr: pgx.ErrNoRows}

	_, err := newTestService(t, store).Operation(context.Background(), "createDomain")
	require.ErrorIs(t, err, ErrOperationNotFound)
}

func TestSetOperationRejectsAPlatformOperation(t *testing.T) {
	store := &fakeStore{}

	_, err := newTestService(t, store).SetOperation(
		context.Background(), "getGlobalMTARateLimitOverride", RequestPolicy{RequestsPerMinute: 1, Burst: 1},
	)
	require.ErrorIs(t, err, ErrOperationNotRateLimitable)
	assert.Nil(t, store.upsertOperationParams)
}

func TestSetOperationStoresTheDefault(t *testing.T) {
	store := &fakeStore{}

	operation, err := newTestService(t, store).SetOperation(
		context.Background(), "createDomain", RequestPolicy{RequestsPerMinute: 60, Burst: 10},
	)
	require.NoError(t, err)

	require.NotNil(t, store.upsertOperationParams)
	assert.Equal(t, "createDomain", store.upsertOperationParams.OperationID)
	assert.Equal(t, 60.0, operation.Policy.RequestsPerMinute)
}

func TestTenantOperationRejectsAnUnknownWorkspace(t *testing.T) {
	store := &fakeStore{workspaceErr: pgx.ErrNoRows}

	_, err := newTestService(t, store).TenantOperation(context.Background(), "acme", "createDomain")
	require.ErrorIs(t, err, tenant.ErrNotFound)
}

func TestTenantOperationRequiresADefault(t *testing.T) {
	store := &fakeStore{workspace: db.Tenant{ID: uuid.New(), Slug: "acme"}, operationErr: pgx.ErrNoRows}

	_, err := newTestService(t, store).TenantOperation(context.Background(), "acme", "createDomain")
	require.ErrorIs(t, err, ErrOperationNotFound)
}

func TestTenantOperationReportsTheDefaultWhenNoOverrideExists(t *testing.T) {
	store := &fakeStore{
		workspace:          db.Tenant{ID: uuid.New(), Slug: "acme"},
		operation:          db.ControlPlaneOperationRateLimit{OperationID: "createDomain", RequestsPerMinute: 60, Burst: 10},
		tenantOperationErr: pgx.ErrNoRows,
	}

	view, err := newTestService(t, store).TenantOperation(context.Background(), "acme", "createDomain")
	require.NoError(t, err)
	assert.Nil(t, view.Override)
	assert.Equal(t, 60.0, view.Inherited.RequestsPerMinute)
	assert.Equal(t, 60.0, view.Effective.RequestsPerMinute)
	assert.Equal(t, sourceDefault, view.Source)
}

func TestTenantOperationReportsTheOverride(t *testing.T) {
	workspaceID := uuid.New()
	store := &fakeStore{
		workspace: db.Tenant{ID: workspaceID, Slug: "acme"},
		operation: db.ControlPlaneOperationRateLimit{OperationID: "createDomain", RequestsPerMinute: 60, Burst: 10},
		tenantOperation: db.TenantControlPlaneOperationRateLimitOverride{
			TenantID: workspaceID, OperationID: "createDomain", RequestsPerMinute: 120, Burst: 20,
		},
	}

	view, err := newTestService(t, store).TenantOperation(context.Background(), "acme", "createDomain")
	require.NoError(t, err)
	require.NotNil(t, view.Override)
	assert.Equal(t, 120.0, view.Override.RequestsPerMinute)
	assert.Equal(t, 60.0, view.Inherited.RequestsPerMinute)
	assert.Equal(t, 120.0, view.Effective.RequestsPerMinute)
	assert.Equal(t, sourceTenant, view.Source)
}

func TestSetTenantOperationRejectsAPlatformOperation(t *testing.T) {
	store := &fakeStore{}

	_, err := newTestService(t, store).SetTenantOperation(
		context.Background(), "acme", "getGlobalMTARateLimitOverride", RequestPolicy{RequestsPerMinute: 1, Burst: 1},
	)
	require.ErrorIs(t, err, ErrOperationNotRateLimitable)
	assert.Nil(t, store.upsertTenantOperationParams)
}

func TestSetTenantOperationRequiresADefault(t *testing.T) {
	store := &fakeStore{
		workspace: db.Tenant{ID: uuid.New(), Slug: "acme"}, upsertTenantOperationErr: pgx.ErrNoRows,
	}

	_, err := newTestService(t, store).SetTenantOperation(
		context.Background(), "acme", "createDomain", RequestPolicy{RequestsPerMinute: 1, Burst: 1},
	)
	require.ErrorIs(t, err, ErrOperationNotFound)
}

func TestSetTenantOperationStoresTheOverride(t *testing.T) {
	workspaceID := uuid.New()
	store := &fakeStore{
		workspace: db.Tenant{ID: workspaceID, Slug: "acme"},
		operation: db.ControlPlaneOperationRateLimit{OperationID: "createDomain", RequestsPerMinute: 60, Burst: 10},
	}

	view, err := newTestService(t, store).SetTenantOperation(
		context.Background(), "acme", "createDomain", RequestPolicy{RequestsPerMinute: 120, Burst: 20},
	)
	require.NoError(t, err)

	require.NotNil(t, store.upsertTenantOperationParams)
	assert.Equal(t, workspaceID, store.upsertTenantOperationParams.TenantID)
	require.NotNil(t, view.Override)
	assert.Equal(t, 120.0, view.Override.RequestsPerMinute)
	assert.Equal(t, sourceTenant, view.Source)
}

func TestDeleteOperationsAreIdempotent(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	listenerID := uuid.New()
	store := &fakeStore{
		workspace: db.Tenant{ID: workspace.ID, Slug: "acme"},
		listener:  db.Listener{ID: listenerID, TenantID: workspace.ID, ListenerType: mailfacts.ListenerMTA},
	}
	svc := newTestService(t, store)

	require.NoError(t, svc.DeleteGlobalOverride(context.Background()))
	require.NoError(t, svc.DeleteTenantOverride(context.Background(), workspace))
	require.NoError(t, svc.DeleteListenerOverride(context.Background(), workspace, listenerID))
	require.NoError(t, svc.DeleteOperation(context.Background(), "createDomain"))
	require.NoError(t, svc.DeleteTenantOperation(context.Background(), "acme", "createDomain"))
}

func TestNewServiceRequiresAStore(t *testing.T) {
	_, err := NewService(Options{})
	require.Error(t, err)
}

// ptr returns a pointer to v, for a combined row's nullable columns.
func ptr[T any](v T) *T { return &v }

// TestErrorTableCoversEverySentinel guards the sentinels this package maps against accidental
// removal from the table.
func TestErrorTableCoversEverySentinel(t *testing.T) {
	sentinels := []error{
		ErrListenerNotFound, ErrListenerNotMTA, ErrMessageRateTooHigh, ErrRecipientRateTooHigh,
		ErrTaskRateTooHigh, ErrBurstTooHigh, ErrMaxConcurrencyTooHigh, ErrOperationNotFound,
		ErrOperationNotRateLimitable,
	}
	for _, sentinel := range sentinels {
		require.True(t, mapped(Errors, sentinel), "no problem mapping for %v", sentinel)
	}
}

// mapped reports whether table maps err.
func mapped(table []api.Mapping, err error) bool {
	for _, m := range table {
		if errors.Is(m.Err, err) {
			return true
		}
	}
	return false
}
