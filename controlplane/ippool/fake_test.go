package ippool

import (
	"context"
	"log/slog"
	"net/netip"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

// fakeStore answers the operations a test exercises. The embedded Querier is nil, so an operation
// a test did not expect panics instead of silently succeeding.
type fakeStore struct {
	db.Querier

	pool       db.IpPool
	poolErr    error
	pools      []db.IpPool
	listErr    error
	listParams *db.ListIPPoolsParams

	createParams *db.CreateIPPoolParams
	createErr    error
	reconcile    *db.ReconcileIPPoolParams
	reconcileErr error
	deleteErr    error

	leasesByPool   []db.DedicatedIpLease
	leasedPools    []db.ListDedicatedIPPoolsByTenantRow
	leasedPoolArgs *db.ListDedicatedIPPoolsByTenantParams

	address          db.IpAddress
	addressByAddrErr error
	addressByPoolErr error
	addresses        []db.IpAddress
	addressListErr   error
	addressParams    *db.ListIPAddressesByPoolParams
	reported         *db.ReportIPAddressParams
	reportErr        error
	assigned         *db.AssignIPAddressParams
	assignErr        error
	statusParams     *db.UpdateIPAddressStatusParams
	statusErr        error
	deleteAddrErr    error

	tenant          db.Tenant
	tenantErr       error
	lockErr         error
	derivedRef      string
	deriveErr       error
	createdLease    *db.CreateDedicatedIPLeaseParams
	createLeaseErr  error
	lease           db.DedicatedIpLease
	getLeaseErr     error
	leaseRows       []db.ListDedicatedIPLeasesRow
	leaseListErr    error
	leaseListParams *db.ListDedicatedIPLeasesParams
	deleteLeaseErr  error

	quotas    db.GetEffectiveTenantQuotasRow
	quotasErr error
	usage     db.GetTenantQuotaUsageRow
	usageErr  error
	count     int64
	countErr  error

	agentAddresses     []db.IpAddress
	unassigned         []db.IpAddress
	unassignedErr      error
	activeAgents       []db.EdgeAgent
	globalSuppressions []db.ListAllGlobalSuppressionsRow
	tenantSuppressions []db.ListAllTenantSuppressionsRow
}

func (f *fakeStore) CreateIPPool(_ context.Context, arg db.CreateIPPoolParams) (db.IpPool, error) {
	f.createParams = &arg
	return f.pool, f.createErr
}

func (f *fakeStore) GetIPPool(context.Context, uuid.UUID) (db.IpPool, error) {
	return f.pool, f.poolErr
}

func (f *fakeStore) ListIPPools(_ context.Context, arg db.ListIPPoolsParams) ([]db.IpPool, error) {
	f.listParams = &arg
	return f.pools, f.listErr
}

func (f *fakeStore) ReconcileIPPool(_ context.Context, arg db.ReconcileIPPoolParams) (db.IpPool, error) {
	f.reconcile = &arg
	return f.pool, f.reconcileErr
}

func (f *fakeStore) DeleteIPPool(context.Context, uuid.UUID) (uuid.UUID, error) {
	return uuid.Nil, f.deleteErr
}

func (f *fakeStore) ListDedicatedIPLeasesByPool(context.Context, uuid.UUID) ([]db.DedicatedIpLease, error) {
	return f.leasesByPool, nil
}

func (f *fakeStore) ListDedicatedIPPoolsByTenant(_ context.Context, arg db.ListDedicatedIPPoolsByTenantParams) ([]db.ListDedicatedIPPoolsByTenantRow, error) {
	f.leasedPoolArgs = &arg
	return f.leasedPools, nil
}

func (f *fakeStore) GetIPAddressByAddress(context.Context, netip.Addr) (db.IpAddress, error) {
	return f.address, f.addressByAddrErr
}

func (f *fakeStore) GetIPAddressByPool(context.Context, db.GetIPAddressByPoolParams) (db.IpAddress, error) {
	return f.address, f.addressByPoolErr
}

func (f *fakeStore) ListIPAddressesByPool(_ context.Context, arg db.ListIPAddressesByPoolParams) ([]db.IpAddress, error) {
	f.addressParams = &arg
	return f.addresses, f.addressListErr
}

func (f *fakeStore) ListIPAddressesByAgent(context.Context, pgtype.UUID) ([]db.IpAddress, error) {
	return f.agentAddresses, nil
}

func (f *fakeStore) ListUnassignedIPAddresses(context.Context) ([]db.IpAddress, error) {
	return f.unassigned, f.unassignedErr
}

func (f *fakeStore) ListActiveEdgeAgents(context.Context) ([]db.EdgeAgent, error) {
	return f.activeAgents, nil
}

func (f *fakeStore) ListAllGlobalSuppressions(context.Context) ([]db.ListAllGlobalSuppressionsRow, error) {
	return f.globalSuppressions, nil
}

func (f *fakeStore) ListAllTenantSuppressions(context.Context) ([]db.ListAllTenantSuppressionsRow, error) {
	return f.tenantSuppressions, nil
}

func (f *fakeStore) UpdateIPAddressStatus(_ context.Context, arg db.UpdateIPAddressStatusParams) (db.IpAddress, error) {
	f.statusParams = &arg
	return f.address, f.statusErr
}

func (f *fakeStore) DeleteIPAddress(context.Context, uuid.UUID) (uuid.UUID, error) {
	return uuid.Nil, f.deleteAddrErr
}

func (f *fakeStore) GetTenantBySlug(context.Context, string) (db.Tenant, error) {
	return f.tenant, f.tenantErr
}

func (f *fakeStore) LockTenantForDedicatedIPLeaseCreate(context.Context, uuid.UUID) (uuid.UUID, error) {
	return f.tenant.ID, f.lockErr
}

func (f *fakeStore) LockDedicatedPoolTenantsForIPAddressAssign(context.Context, uuid.UUID) ([]uuid.UUID, error) {
	return nil, f.lockErr
}

func (f *fakeStore) LockIPPoolForIPAddressAssign(context.Context, uuid.UUID) (uuid.UUID, error) {
	return uuid.Nil, f.lockErr
}

func (f *fakeStore) DeriveDedicatedIPLeaseRef(context.Context, db.DeriveDedicatedIPLeaseRefParams) (string, error) {
	return f.derivedRef, f.deriveErr
}

func (f *fakeStore) CreateDedicatedIPLease(_ context.Context, arg db.CreateDedicatedIPLeaseParams) (db.DedicatedIpLease, error) {
	f.createdLease = &arg
	if f.createLeaseErr != nil {
		return db.DedicatedIpLease{}, f.createLeaseErr
	}
	return db.DedicatedIpLease{TenantID: arg.TenantID, PoolID: arg.PoolID, Ref: arg.Ref}, nil
}

func (f *fakeStore) GetDedicatedIPLease(context.Context, db.GetDedicatedIPLeaseParams) (db.DedicatedIpLease, error) {
	return f.lease, f.getLeaseErr
}

func (f *fakeStore) ListDedicatedIPLeases(_ context.Context, arg db.ListDedicatedIPLeasesParams) ([]db.ListDedicatedIPLeasesRow, error) {
	f.leaseListParams = &arg
	return f.leaseRows, f.leaseListErr
}

func (f *fakeStore) DeleteDedicatedIPLease(context.Context, db.DeleteDedicatedIPLeaseParams) (db.DedicatedIpLease, error) {
	return db.DedicatedIpLease{}, f.deleteLeaseErr
}

func (f *fakeStore) ReportIPAddress(_ context.Context, arg db.ReportIPAddressParams) (db.IpAddress, error) {
	f.reported = &arg
	if f.reportErr != nil {
		return db.IpAddress{}, f.reportErr
	}
	return f.address, nil
}

func (f *fakeStore) AssignIPAddress(_ context.Context, arg db.AssignIPAddressParams) (db.IpAddress, error) {
	f.assigned = &arg
	if f.assignErr != nil {
		return db.IpAddress{}, f.assignErr
	}
	assigned := f.address
	assigned.PoolID = pgtype.UUID{Bytes: arg.PoolID, Valid: true}
	assigned.WarmupStartedAt = arg.WarmupStartedAt
	return assigned, nil
}

func (f *fakeStore) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	if f.quotasErr != nil {
		return db.GetEffectiveTenantQuotasRow{}, f.quotasErr
	}
	if f.quotas == (db.GetEffectiveTenantQuotasRow{}) {
		return db.GetEffectiveTenantQuotasRow{MaxDedicatedIpLeases: -1, MaxDedicatedIpAddresses: -1}, nil
	}
	return f.quotas, nil
}

func (f *fakeStore) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return f.usage, f.usageErr
}

func (f *fakeStore) CountIPAddressesByPool(context.Context, pgtype.UUID) (int64, error) {
	return f.count, f.countErr
}

// directTx runs the transaction's function against the fake store, which satisfies db.Querier
// through its embedded interface.
type directTx struct{ q db.Querier }

func (d directTx) RunInTx(_ context.Context, fn func(db.Querier) error) error { return fn(d.q) }

func newService(t *testing.T, store Store) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: store, Tx: directTx{q: store.(db.Querier)}})
	require.NoError(t, err)
	return svc
}

func newErrors(t *testing.T) *api.Errors {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return errs
}

func uniqueViolation(constraint string) error {
	return &pgconn.PgError{Code: "23505", ConstraintName: constraint}
}

func checkViolation(constraint string) error {
	return &pgconn.PgError{Code: "23514", ConstraintName: constraint}
}

// fakeBucket is a key-value bucket in memory.
type fakeBucket struct {
	values  map[string][]byte
	deleted []string
	err     error
}

func (b *fakeBucket) Put(_ context.Context, key string, value []byte) (uint64, error) {
	if b.err != nil {
		return 0, b.err
	}
	if b.values == nil {
		b.values = map[string][]byte{}
	}
	b.values[key] = value
	return 1, nil
}

func (b *fakeBucket) Delete(_ context.Context, key string, _ ...jetstream.KVDeleteOpt) error {
	if b.err != nil {
		return b.err
	}
	b.deleted = append(b.deleted, key)
	delete(b.values, key)
	return nil
}

func (b *fakeBucket) ListKeys(context.Context, ...jetstream.WatchOpt) (jetstream.KeyLister, error) {
	if b.err != nil {
		return nil, b.err
	}
	keys := make([]string, 0, len(b.values))
	for key := range b.values {
		keys = append(keys, key)
	}
	return fakeKeyLister(keys), nil
}

type fakeKeyLister []string

func (l fakeKeyLister) Keys() <-chan string {
	keys := make(chan string, len(l))
	for _, key := range l {
		keys <- key
	}
	close(keys)
	return keys
}

func (fakeKeyLister) Stop() error { return nil }

type fakeStreams struct {
	poolIDs  []uuid.UUID
	existing []uuid.UUID
	deleted  []uuid.UUID
	err      error
}

func (s *fakeStreams) EnsurePoolStream(_ context.Context, poolID uuid.UUID) error {
	s.poolIDs = append(s.poolIDs, poolID)
	return s.err
}

func (s *fakeStreams) DeletePoolStream(_ context.Context, poolID uuid.UUID) error {
	s.deleted = append(s.deleted, poolID)
	return s.err
}

func (s *fakeStreams) PoolStreamIDs(context.Context) ([]uuid.UUID, error) {
	return s.existing, s.err
}

type fakeSchedules struct {
	schedules map[uuid.UUID]db.WarmupSchedule
}

func (s *fakeSchedules) GetWarmupSchedule(_ context.Context, id uuid.UUID) (db.WarmupSchedule, error) {
	schedule, ok := s.schedules[id]
	if !ok {
		return db.WarmupSchedule{}, pgx.ErrNoRows
	}
	return schedule, nil
}

func mustAddr(value string) netip.Addr { return netip.MustParseAddr(value) }
