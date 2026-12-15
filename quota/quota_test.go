// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"context"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

// fakeQueries answers the limits and counts a test needs. A per-tenant map, when set, wins over the
// single limits and usage values.
type fakeQueries struct {
	limits         db.GetEffectiveTenantQuotasRow
	usage          db.GetTenantQuotaUsageRow
	limitsByTenant map[uuid.UUID]db.GetEffectiveTenantQuotasRow
	usageByTenant  map[uuid.UUID]db.GetTenantQuotaUsageRow
	credentials    int64
	subscriptions  int64
	setMembers     int64
	poolAddresses  int64
	leases         []db.DedicatedIpLease
}

func (q *fakeQueries) GetEffectiveTenantQuotas(_ context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	if row, ok := q.limitsByTenant[tenantID]; ok {
		return row, nil
	}
	return q.limits, nil
}

func (q *fakeQueries) GetTenantQuotaUsage(_ context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	if row, ok := q.usageByTenant[tenantID]; ok {
		return row, nil
	}
	return q.usage, nil
}

func (q *fakeQueries) CountListenerCredentialsByListener(context.Context, uuid.UUID) (int64, error) {
	return q.credentials, nil
}

func (q *fakeQueries) CountWebhookSubscriptionsByListener(context.Context, uuid.UUID) (int64, error) {
	return q.subscriptions, nil
}

func (q *fakeQueries) CountRecipientSetMembers(context.Context, uuid.UUID) (int64, error) {
	return q.setMembers, nil
}

func (q *fakeQueries) CountIPAddressesByPool(context.Context, *uuid.UUID) (int64, error) {
	return q.poolAddresses, nil
}

func (q *fakeQueries) ListDedicatedIPLeasesByPool(context.Context, uuid.UUID) ([]db.DedicatedIpLease, error) {
	return q.leases, nil
}

func newEnforcer(t *testing.T, queries *fakeQueries) *Enforcer {
	t.Helper()
	enforcer, err := New(queries)
	require.NoError(t, err)
	return enforcer
}

func TestNewRejectsMissingQueries(t *testing.T) {
	_, err := New(nil)
	require.Error(t, err)
}

func TestCheckAllowsUnlimitedResource(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits: db.GetEffectiveTenantQuotasRow{MaxDomains: -1},
		usage:  db.GetTenantQuotaUsageRow{Domains: 1000},
	})

	require.NoError(t, enforcer.CheckDomainCreate(context.Background(), uuid.New()))
}

func TestCheckRejectsResourceAtLimit(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits: db.GetEffectiveTenantQuotasRow{MaxDomains: 2},
		usage:  db.GetTenantQuotaUsageRow{Domains: 2},
	})

	err := enforcer.CheckDomainCreate(context.Background(), uuid.New())

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, Domains, exceeded.Resource)
	assert.EqualValues(t, 2, exceeded.Limit)
	assert.EqualValues(t, 2, exceeded.Usage)
}

func TestCheckAllowsWriteUpToLimit(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits: db.GetEffectiveTenantQuotasRow{MaxDomains: 3},
		usage:  db.GetTenantQuotaUsageRow{Domains: 2},
	})

	require.NoError(t, enforcer.CheckDomainCreate(context.Background(), uuid.New()))
}

func TestCheckListenerTypeQuota(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits: db.GetEffectiveTenantQuotasRow{MaxSubmissionListeners: 1, MaxMtaListeners: -1},
		usage:  db.GetTenantQuotaUsageRow{SubmissionListeners: 1},
	})

	err := enforcer.CheckListenerCreate(context.Background(), uuid.New(), ListenerSubmission)

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, SubmissionListeners, exceeded.Resource)

	require.NoError(t, enforcer.CheckListenerCreate(context.Background(), uuid.New(), ListenerMTA))
}

func TestCheckListenerCredentialPerListener(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits:      db.GetEffectiveTenantQuotasRow{MaxListenerCredentials: -1, MaxListenerCredentialsPerListener: 2},
		usage:       db.GetTenantQuotaUsageRow{ListenerCredentials: 50},
		credentials: 2,
	})

	err := enforcer.CheckListenerCredentialCreate(context.Background(), uuid.New(), uuid.New())

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, ListenerCredentialsPerListener, exceeded.Resource)
	assert.EqualValues(t, 2, exceeded.Limit)
	assert.EqualValues(t, 2, exceeded.Usage)
}

func TestCheckWebhookSubscriptionPerListener(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits:        db.GetEffectiveTenantQuotasRow{MaxWebhookSubscriptionsPerListener: 2},
		subscriptions: 2,
	})

	err := enforcer.CheckWebhookSubscriptionCreate(context.Background(), uuid.New(), uuid.New())

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, WebhookSubscriptionsPerListener, exceeded.Resource)
	assert.EqualValues(t, 2, exceeded.Limit)
	assert.EqualValues(t, 2, exceeded.Usage)
}

func TestCheckWebhookSubscriptionUnlimited(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits:        db.GetEffectiveTenantQuotasRow{MaxWebhookSubscriptionsPerListener: -1},
		subscriptions: 1000,
	})

	require.NoError(t, enforcer.CheckWebhookSubscriptionCreate(context.Background(), uuid.New(), uuid.New()))
}

func TestCheckListenerCredentialTotal(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits: db.GetEffectiveTenantQuotasRow{MaxListenerCredentials: 3, MaxListenerCredentialsPerListener: -1},
		usage:  db.GetTenantQuotaUsageRow{ListenerCredentials: 3},
	})

	err := enforcer.CheckListenerCredentialCreate(context.Background(), uuid.New(), uuid.New())

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, ListenerCredentials, exceeded.Resource)
	assert.EqualValues(t, 3, exceeded.Limit)
}

func TestCheckRecipientSetAtLimit(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits: db.GetEffectiveTenantQuotasRow{MaxRecipientSets: 2},
		usage:  db.GetTenantQuotaUsageRow{RecipientSets: 2},
	})

	err := enforcer.CheckRecipientSetCreate(context.Background(), uuid.New())

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, RecipientSets, exceeded.Resource)
}

func TestCheckScriptRevisionSourceAndRetention(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits: db.GetEffectiveTenantQuotasRow{MaxScriptSourceBytes: 100, MaxScriptRevisionsPerListener: 7},
	})

	err := enforcer.CheckScriptRevisionCreate(context.Background(), uuid.New(), 101)

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, ScriptSourceBytes, exceeded.Resource)
	assert.EqualValues(t, 100, exceeded.Limit)
	assert.EqualValues(t, 101, exceeded.Usage)

	require.NoError(t, enforcer.CheckScriptRevisionCreate(context.Background(), uuid.New(), 100))

	retention, err := enforcer.ScriptRevisionRetention(context.Background(), uuid.New())
	require.NoError(t, err)
	assert.EqualValues(t, 7, retention)
}

func TestCheckRecipientSetMembersPerSet(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits: db.GetEffectiveTenantQuotasRow{
			MaxRecipientSetMembers:       10,
			MaxRecipientSetMembersPerSet: 3,
		},
		usage:      db.GetTenantQuotaUsageRow{RecipientSetMembers: 5},
		setMembers: 2,
	})

	err := enforcer.CheckRecipientSetMembersCreate(context.Background(), uuid.New(), uuid.New(), 2)

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, RecipientSetMembersPerSet, exceeded.Resource)
	assert.EqualValues(t, 3, exceeded.Limit)
	assert.EqualValues(t, 2, exceeded.Usage)
}

func TestCheckDedicatedIPLeaseCountsPoolAddresses(t *testing.T) {
	enforcer := newEnforcer(t, &fakeQueries{
		limits: db.GetEffectiveTenantQuotasRow{
			MaxDedicatedIpLeases:    3,
			MaxDedicatedIpAddresses: 4,
		},
		usage: db.GetTenantQuotaUsageRow{
			DedicatedIpLeases:    1,
			DedicatedIpAddresses: 3,
		},
		poolAddresses: 2,
	})

	err := enforcer.CheckDedicatedIPLeaseCreate(context.Background(), uuid.New(), uuid.New())

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, DedicatedIPAddresses, exceeded.Resource)
	assert.EqualValues(t, 4, exceeded.Limit)
	assert.EqualValues(t, 3, exceeded.Usage)
}

func TestCheckDedicatedIPAddressChecksEveryLeasingTenant(t *testing.T) {
	over := uuid.New()
	fine := uuid.New()
	enforcer := newEnforcer(t, &fakeQueries{
		limitsByTenant: map[uuid.UUID]db.GetEffectiveTenantQuotasRow{
			fine: {MaxDedicatedIpAddresses: 10},
			over: {MaxDedicatedIpAddresses: 3},
		},
		usageByTenant: map[uuid.UUID]db.GetTenantQuotaUsageRow{
			fine: {DedicatedIpAddresses: 2},
			over: {DedicatedIpAddresses: 3},
		},
		leases: []db.DedicatedIpLease{{TenantID: fine}, {TenantID: over}},
	})

	err := enforcer.CheckDedicatedIPAddressCreate(context.Background(), uuid.New())

	var exceeded *Error
	require.ErrorAs(t, err, &exceeded)
	assert.Equal(t, DedicatedIPAddresses, exceeded.Resource)
	assert.EqualValues(t, 3, exceeded.Limit)
}
