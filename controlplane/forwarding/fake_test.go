// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package forwarding

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

// testNow is the clock every test sees, so a cooldown, a window, and a token expiry are decided
// rather than waited for.
var testNow = time.Date(2026, time.May, 1, 12, 0, 0, 0, time.UTC)

// fakeStore answers the operations a test exercises and records what the service asked it. A
// method a test does not configure yields the "no such row" a fresh database would.
type fakeStore struct {
	byTenant    db.SmtpForwardDestination
	byTenantErr error
	byRef       db.SmtpForwardDestination
	byRefErr    error

	listRows        []db.ListSMTPForwardDestinationsByTenantRow
	listReverseRows []db.ListSMTPForwardDestinationsByTenantReverseRow
	listErr         error

	deleteRow db.SmtpForwardDestination
	deleteErr error

	latest    db.SystemMailJob
	latestErr error
	token     db.SystemMailJob
	tokenErr  error

	tenantRow db.Tenant
	tenantErr error

	lockedTenantErr   error
	created           db.SmtpForwardDestination
	createdErr        error
	recentCount       int64
	recentErr         error
	enqueueErr        error
	cancelErr         error
	clearErr          error
	lockedDest        db.SmtpForwardDestination
	lockedDestErr     error
	consumeErr        error
	verifyEmail       db.SmtpForwardDestination
	verifyEmailErr    error
	verifyPlatform    db.SmtpForwardDestination
	verifyPlatformErr error
	auditErr          error

	createParams         *db.CreateSMTPForwardDestinationParams
	enqueueParams        *db.EnqueueSystemMailJobParams
	cancelParams         *db.CancelPendingSystemMailJobsByResourceParams
	clearParams          *db.ClearSystemMailJobTokensByResourceParams
	consumeParams        *db.ConsumeSystemMailJobTokenParams
	verifyEmailParams    *db.VerifySMTPForwardDestinationByEmailParams
	verifyPlatformParams *db.VerifySMTPForwardDestinationByPlatformParams
	auditParams          *db.CreateAuditLogParams
	lockCalls            int
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		byTenantErr: pgx.ErrNoRows, byRefErr: pgx.ErrNoRows, latestErr: pgx.ErrNoRows,
		deleteErr: pgx.ErrNoRows,
		tokenErr:  pgx.ErrNoRows, tenantErr: pgx.ErrNoRows, lockedDestErr: pgx.ErrNoRows,
		verifyEmailErr: pgx.ErrNoRows, verifyPlatformErr: pgx.ErrNoRows,
	}
}

func (f *fakeStore) GetSMTPForwardDestinationByTenant(_ context.Context, _ db.GetSMTPForwardDestinationByTenantParams) (db.SmtpForwardDestination, error) {
	return f.byTenant, f.byTenantErr
}

func (f *fakeStore) GetSMTPForwardDestinationByRef(_ context.Context, _ db.GetSMTPForwardDestinationByRefParams) (db.SmtpForwardDestination, error) {
	return f.byRef, f.byRefErr
}

func (f *fakeStore) ListSMTPForwardDestinationsByTenant(_ context.Context, _ db.ListSMTPForwardDestinationsByTenantParams) ([]db.ListSMTPForwardDestinationsByTenantRow, error) {
	return f.listRows, f.listErr
}

func (f *fakeStore) ListSMTPForwardDestinationsByTenantReverse(_ context.Context, _ db.ListSMTPForwardDestinationsByTenantReverseParams) ([]db.ListSMTPForwardDestinationsByTenantReverseRow, error) {
	return f.listReverseRows, f.listErr
}

func (f *fakeStore) DeleteSMTPForwardDestinationByTenant(_ context.Context, _ db.DeleteSMTPForwardDestinationByTenantParams) (db.SmtpForwardDestination, error) {
	return f.deleteRow, f.deleteErr
}

func (f *fakeStore) GetLatestSystemMailJobByResource(_ context.Context, _ db.GetLatestSystemMailJobByResourceParams) (db.SystemMailJob, error) {
	return f.latest, f.latestErr
}

func (f *fakeStore) GetSystemMailJobByTokenHash(_ context.Context, _ []byte) (db.SystemMailJob, error) {
	return f.token, f.tokenErr
}

func (f *fakeStore) GetTenantBySlug(_ context.Context, _ string) (db.Tenant, error) {
	return f.tenantRow, f.tenantErr
}

// fakeTx runs a resource's transaction against the fake store. The embedded Querier makes the fake
// satisfy db.Querier; only the methods the service calls are overridden, so any other call is a
// test failure rather than an accidental query.
type fakeTx struct {
	store *fakeStore
}

func (f fakeTx) RunInTx(ctx context.Context, fn func(db.Querier) error) error {
	return fn(fakeQuerier{store: f.store})
}

type fakeQuerier struct {
	db.Querier
	store *fakeStore
}

func (q fakeQuerier) LockTenantForSMTPForwardDestinationCreate(_ context.Context, id uuid.UUID) (uuid.UUID, error) {
	q.store.lockCalls++
	return id, q.store.lockedTenantErr
}

func (q fakeQuerier) GetSMTPForwardDestinationByRef(ctx context.Context, arg db.GetSMTPForwardDestinationByRefParams) (db.SmtpForwardDestination, error) {
	return q.store.GetSMTPForwardDestinationByRef(ctx, arg)
}

func (q fakeQuerier) CreateSMTPForwardDestination(_ context.Context, arg db.CreateSMTPForwardDestinationParams) (db.SmtpForwardDestination, error) {
	q.store.createParams = &arg
	return q.store.created, q.store.createdErr
}

func (q fakeQuerier) CountRecentSystemMailJobsByTenant(_ context.Context, _ db.CountRecentSystemMailJobsByTenantParams) (int64, error) {
	return q.store.recentCount, q.store.recentErr
}

func (q fakeQuerier) EnqueueSystemMailJob(_ context.Context, arg db.EnqueueSystemMailJobParams) (db.SystemMailJob, error) {
	q.store.enqueueParams = &arg
	return db.SystemMailJob{}, q.store.enqueueErr
}

func (q fakeQuerier) CancelPendingSystemMailJobsByResource(_ context.Context, arg db.CancelPendingSystemMailJobsByResourceParams) error {
	q.store.cancelParams = &arg
	return q.store.cancelErr
}

func (q fakeQuerier) ClearSystemMailJobTokensByResource(_ context.Context, arg db.ClearSystemMailJobTokensByResourceParams) error {
	q.store.clearParams = &arg
	return q.store.clearErr
}

func (q fakeQuerier) LockSMTPForwardDestinationByTenant(_ context.Context, _ db.LockSMTPForwardDestinationByTenantParams) (db.SmtpForwardDestination, error) {
	return q.store.lockedDest, q.store.lockedDestErr
}

func (q fakeQuerier) GetLatestSystemMailJobByResource(ctx context.Context, arg db.GetLatestSystemMailJobByResourceParams) (db.SystemMailJob, error) {
	return q.store.GetLatestSystemMailJobByResource(ctx, arg)
}

func (q fakeQuerier) ConsumeSystemMailJobToken(_ context.Context, arg db.ConsumeSystemMailJobTokenParams) (db.SystemMailJob, error) {
	q.store.consumeParams = &arg
	return db.SystemMailJob{}, q.store.consumeErr
}

func (q fakeQuerier) VerifySMTPForwardDestinationByEmail(_ context.Context, arg db.VerifySMTPForwardDestinationByEmailParams) (db.SmtpForwardDestination, error) {
	q.store.verifyEmailParams = &arg
	return q.store.verifyEmail, q.store.verifyEmailErr
}

func (q fakeQuerier) VerifySMTPForwardDestinationByPlatform(_ context.Context, arg db.VerifySMTPForwardDestinationByPlatformParams) (db.SmtpForwardDestination, error) {
	q.store.verifyPlatformParams = &arg
	return q.store.verifyPlatform, q.store.verifyPlatformErr
}

func (q fakeQuerier) CreateAuditLog(_ context.Context, arg db.CreateAuditLogParams) (db.AuditLog, error) {
	q.store.auditParams = &arg
	return db.AuditLog{}, q.store.auditErr
}

func newTestService(t *testing.T, store *fakeStore, mailEnabled bool) *Service {
	t.Helper()
	svc, err := NewService(Options{
		Store: store, Tx: fakeTx{store: store}, MailEnabled: mailEnabled,
		Clock: func() time.Time { return testNow },
	})
	require.NoError(t, err)
	return svc
}

func newTestHandler(t *testing.T, store *fakeStore) *Handler {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return NewHandler(newTestService(t, store, true), errs)
}

// storedDestination is the row Create and SendVerification read back.
func storedDestination(tenantID uuid.UUID) db.SmtpForwardDestination {
	return db.SmtpForwardDestination{
		ID: uuid.New(), TenantID: tenantID, DestinationRef: "fwd_ops", DisplayName: "Operations",
		EmailAddress: "ops@partner.test", VerificationStatus: "pending",
		CreatedAt: testNow.Add(-time.Hour), UpdatedAt: testNow.Add(-time.Hour),
	}
}

// queuedJob is the mail job a destination has after a verification was queued.
func queuedJob(destinationID uuid.UUID, createdAt time.Time) db.SystemMailJob {
	resource, id := resourceType, destinationID.String()
	return db.SystemMailJob{
		ID: uuid.New(), Kind: mailKind, ResourceType: &resource, ResourceID: &id,
		Status: "queued", CreatedAt: createdAt,
	}
}

// tokenJob is a mail job carrying a live confirmation token for a destination.
func tokenJob(tenantID, destinationID uuid.UUID) db.SystemMailJob {
	job := queuedJob(destinationID, testNow.Add(-time.Minute))
	job.TenantID = &tenantID
	job.TokenExpiresAt = pgtype.Timestamptz{Time: testNow.Add(time.Hour), Valid: true}
	return job
}

// dbTenant is the stored workspace a platform operation resolves by slug.
func dbTenant(id uuid.UUID) db.Tenant { return db.Tenant{ID: id, Slug: "acme", Status: "active"} }
