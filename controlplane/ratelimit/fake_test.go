// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"context"
	"testing"

	"uuid"

	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

// fakeStore answers the operations a test exercises; every method returns what the test set.
type fakeStore struct {
	global    db.GlobalMtaRateLimitOverride
	globalErr error

	upsertGlobalParams *db.UpsertGlobalMTARateLimitOverrideParams

	tenantRow          db.TenantMtaRateLimitOverride
	tenantErr          error
	upsertTenantParams *db.UpsertTenantMTARateLimitOverrideParams

	listener             db.Listener
	listenerErr          error
	combined             db.GetMTARateLimitOverridesForListenerRow
	combinedErr          error
	upsertListenerParams *db.UpsertListenerMTARateLimitOverrideParams

	quotas    db.GetEffectiveTenantQuotasRow
	quotasErr error

	workspace    db.Tenant
	workspaceErr error

	operations    []db.ControlPlaneOperationRateLimit
	operationsErr error

	operation             db.ControlPlaneOperationRateLimit
	operationErr          error
	upsertOperationParams *db.UpsertControlPlaneOperationRateLimitParams

	tenantOperation             db.TenantControlPlaneOperationRateLimitOverride
	tenantOperationErr          error
	upsertTenantOperationParams *db.UpsertTenantControlPlaneOperationRateLimitOverrideParams
	upsertTenantOperationErr    error
}

func (f *fakeStore) GetGlobalMTARateLimitOverride(context.Context) (db.GlobalMtaRateLimitOverride, error) {
	return f.global, f.globalErr
}

func (f *fakeStore) UpsertGlobalMTARateLimitOverride(_ context.Context, arg db.UpsertGlobalMTARateLimitOverrideParams) (db.GlobalMtaRateLimitOverride, error) {
	f.upsertGlobalParams = &arg
	return db.GlobalMtaRateLimitOverride{
		Singleton: true, MessageRatePerMinute: arg.MessageRatePerMinute, RecipientRatePerMinute: arg.RecipientRatePerMinute,
		TaskRatePerMinute: arg.TaskRatePerMinute, Burst: arg.Burst, MaxConcurrency: arg.MaxConcurrency,
	}, nil
}

func (f *fakeStore) DeleteGlobalMTARateLimitOverride(context.Context) error { return nil }

func (f *fakeStore) GetTenantMTARateLimitOverride(context.Context, uuid.UUID) (db.TenantMtaRateLimitOverride, error) {
	return f.tenantRow, f.tenantErr
}

func (f *fakeStore) UpsertTenantMTARateLimitOverride(_ context.Context, arg db.UpsertTenantMTARateLimitOverrideParams) (db.TenantMtaRateLimitOverride, error) {
	f.upsertTenantParams = &arg
	return db.TenantMtaRateLimitOverride{
		TenantID: arg.TenantID, MessageRatePerMinute: arg.MessageRatePerMinute, RecipientRatePerMinute: arg.RecipientRatePerMinute,
		TaskRatePerMinute: arg.TaskRatePerMinute, Burst: arg.Burst, MaxConcurrency: arg.MaxConcurrency,
	}, nil
}

func (f *fakeStore) DeleteTenantMTARateLimitOverride(context.Context, uuid.UUID) error { return nil }

func (f *fakeStore) GetMTARateLimitOverridesForListener(context.Context, uuid.UUID) (db.GetMTARateLimitOverridesForListenerRow, error) {
	return f.combined, f.combinedErr
}

func (f *fakeStore) UpsertListenerMTARateLimitOverride(_ context.Context, arg db.UpsertListenerMTARateLimitOverrideParams) (db.ListenerMtaRateLimitOverride, error) {
	f.upsertListenerParams = &arg
	return db.ListenerMtaRateLimitOverride{
		ListenerID: arg.ListenerID, TenantID: arg.TenantID, MessageRatePerMinute: arg.MessageRatePerMinute,
		RecipientRatePerMinute: arg.RecipientRatePerMinute, TaskRatePerMinute: arg.TaskRatePerMinute,
		Burst: arg.Burst, MaxConcurrency: arg.MaxConcurrency,
	}, nil
}

func (f *fakeStore) DeleteListenerMTARateLimitOverride(context.Context, uuid.UUID) error { return nil }

func (f *fakeStore) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return f.quotas, f.quotasErr
}

func (f *fakeStore) GetListenerByTenant(context.Context, db.GetListenerByTenantParams) (db.Listener, error) {
	return f.listener, f.listenerErr
}

func (f *fakeStore) GetTenantBySlug(context.Context, string) (db.Tenant, error) {
	return f.workspace, f.workspaceErr
}

func (f *fakeStore) ListControlPlaneOperationRateLimits(context.Context) ([]db.ControlPlaneOperationRateLimit, error) {
	return f.operations, f.operationsErr
}

func (f *fakeStore) GetControlPlaneOperationRateLimit(context.Context, string) (db.ControlPlaneOperationRateLimit, error) {
	return f.operation, f.operationErr
}

func (f *fakeStore) UpsertControlPlaneOperationRateLimit(_ context.Context, arg db.UpsertControlPlaneOperationRateLimitParams) (db.ControlPlaneOperationRateLimit, error) {
	f.upsertOperationParams = &arg
	return db.ControlPlaneOperationRateLimit{
		OperationID: arg.OperationID, RequestsPerMinute: arg.RequestsPerMinute, Burst: arg.Burst,
	}, nil
}

func (f *fakeStore) DeleteControlPlaneOperationRateLimit(context.Context, string) error { return nil }

func (f *fakeStore) GetTenantControlPlaneOperationRateLimitOverride(context.Context, db.GetTenantControlPlaneOperationRateLimitOverrideParams) (db.TenantControlPlaneOperationRateLimitOverride, error) {
	return f.tenantOperation, f.tenantOperationErr
}

func (f *fakeStore) UpsertTenantControlPlaneOperationRateLimitOverride(_ context.Context, arg db.UpsertTenantControlPlaneOperationRateLimitOverrideParams) (db.TenantControlPlaneOperationRateLimitOverride, error) {
	f.upsertTenantOperationParams = &arg
	if f.upsertTenantOperationErr != nil {
		return db.TenantControlPlaneOperationRateLimitOverride{}, f.upsertTenantOperationErr
	}
	return db.TenantControlPlaneOperationRateLimitOverride{
		TenantID: arg.TenantID, OperationID: arg.OperationID,
		RequestsPerMinute: arg.RequestsPerMinute, Burst: arg.Burst,
	}, nil
}

func (f *fakeStore) DeleteTenantControlPlaneOperationRateLimitOverride(context.Context, db.DeleteTenantControlPlaneOperationRateLimitOverrideParams) error {
	return nil
}

// newTestService builds the Service over store.
func newTestService(t *testing.T, store Store) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: store})
	require.NoError(t, err)
	return svc
}

// tighter lowers one value of base.
func tighter(base Policy, messageRatePerMinute float64) Policy {
	base.MessageRatePerMinute = messageRatePerMinute
	return base
}

// quotaRow is a workspace guardrail with the given message rate and the default's other values.
func quotaRow(messageRatePerMinute float64) db.GetEffectiveTenantQuotasRow {
	base := defaultPolicy()
	return db.GetEffectiveTenantQuotasRow{
		MtaMessageRatePerMinute: messageRatePerMinute, MtaRecipientRatePerMinute: base.RecipientRatePerMinute,
		MtaTaskRatePerMinute: base.TaskRatePerMinute, MtaBurst: base.Burst, MtaMaxConcurrency: base.MaxConcurrency,
	}
}

// combinedRow is a listener's combined row whose guardrail and tenant policy both allow base.
func combinedRow() db.GetMTARateLimitOverridesForListenerRow {
	base := defaultPolicy()
	return db.GetMTARateLimitOverridesForListenerRow{
		LimitMessageRatePerMinute: base.MessageRatePerMinute, LimitRecipientRatePerMinute: base.RecipientRatePerMinute,
		LimitTaskRatePerMinute: base.TaskRatePerMinute, LimitBurst: base.Burst, LimitMaxConcurrency: base.MaxConcurrency,
	}
}

// withTenantPolicy puts a tenant override in a combined row.
func withTenantPolicy(row db.GetMTARateLimitOverridesForListenerRow, policy Policy) db.GetMTARateLimitOverridesForListenerRow {
	row.TenantMessageRatePerMinute = ptr(policy.MessageRatePerMinute)
	row.TenantRecipientRatePerMinute = ptr(policy.RecipientRatePerMinute)
	row.TenantTaskRatePerMinute = ptr(policy.TaskRatePerMinute)
	row.TenantBurst = ptr(policy.Burst)
	row.TenantMaxConcurrency = ptr(policy.MaxConcurrency)
	return row
}

// withListenerPolicy puts a listener override in a combined row.
func withListenerPolicy(row db.GetMTARateLimitOverridesForListenerRow, policy Policy) db.GetMTARateLimitOverridesForListenerRow {
	row.ListenerMessageRatePerMinute = ptr(policy.MessageRatePerMinute)
	row.ListenerRecipientRatePerMinute = ptr(policy.RecipientRatePerMinute)
	row.ListenerTaskRatePerMinute = ptr(policy.TaskRatePerMinute)
	row.ListenerBurst = ptr(policy.Burst)
	row.ListenerMaxConcurrency = ptr(policy.MaxConcurrency)
	return row
}
