package quota

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

type fakeStore struct {
	profileRow   db.GetLimitProfileWithLimitsByRefRow
	profileErr   error
	profileRows  map[string]db.LimitProfile
	tenantRow    db.Tenant
	tenantErr    error
	overrides    db.TenantLimitOverride
	overridesErr error
	effective    db.GetEffectiveTenantQuotasRow
	usage        db.GetTenantQuotaUsageRow
	listRows     []db.ListLimitProfilesRow
}

func (s *fakeStore) ListLimitProfiles(context.Context, db.ListLimitProfilesParams) ([]db.ListLimitProfilesRow, error) {
	return s.listRows, nil
}

func (s *fakeStore) GetLimitProfileByRef(_ context.Context, ref string) (db.LimitProfile, error) {
	row, ok := s.profileRows[ref]
	if !ok {
		return db.LimitProfile{}, pgx.ErrNoRows
	}
	return row, nil
}

func (s *fakeStore) GetLimitProfileWithLimitsByRef(context.Context, string) (db.GetLimitProfileWithLimitsByRefRow, error) {
	return s.profileRow, s.profileErr
}

func (s *fakeStore) GetTenantBySlug(context.Context, string) (db.Tenant, error) {
	return s.tenantRow, s.tenantErr
}

func (s *fakeStore) GetTenantLimitOverrides(context.Context, uuid.UUID) (db.TenantLimitOverride, error) {
	return s.overrides, s.overridesErr
}

func (s *fakeStore) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return s.effective, nil
}

func (s *fakeStore) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return s.usage, nil
}

type fakeTx struct {
	q *fakeQuerier
}

func (t fakeTx) RunInTx(ctx context.Context, fn func(db.Querier) error) error {
	return fn(t.q)
}

type fakeQuerier struct {
	db.Querier
	profileID  uuid.UUID
	current    db.GetLimitProfileWithLimitsByRefRow
	currentErr error

	created      *db.CreateLimitProfileParams
	createErr    error
	limitParams  *db.UpsertLimitProfileLimitsParams
	limitsErr    error
	updated      *db.UpdateLimitProfileParams
	updateErr    error
	deleted      string
	deleteErr    error
	assigned     *db.SetTenantLimitProfileParams
	assignErr    error
	overrideArgs *db.UpsertTenantLimitOverridesParams
	overrideRow  db.TenantLimitOverride
	overrideErr  error
	overridesDel bool
	overridesErr error
}

func (q *fakeQuerier) CreateLimitProfile(_ context.Context, arg db.CreateLimitProfileParams) (db.LimitProfile, error) {
	q.created = &arg
	return db.LimitProfile{ID: q.profileID, ProfileRef: arg.ProfileRef, DisplayName: arg.DisplayName}, q.createErr
}

func (q *fakeQuerier) UpsertLimitProfileLimits(_ context.Context, arg db.UpsertLimitProfileLimitsParams) (db.LimitProfileLimit, error) {
	q.limitParams = &arg
	return db.LimitProfileLimit{}, q.limitsErr
}

func (q *fakeQuerier) GetLimitProfileWithLimitsByRef(context.Context, string) (db.GetLimitProfileWithLimitsByRefRow, error) {
	return q.current, q.currentErr
}

func (q *fakeQuerier) UpdateLimitProfile(_ context.Context, arg db.UpdateLimitProfileParams) (db.LimitProfile, error) {
	q.updated = &arg
	return db.LimitProfile{ID: q.current.ProfileID, ProfileRef: arg.ProfileRef}, q.updateErr
}

func (q *fakeQuerier) DeleteLimitProfile(_ context.Context, profileRef string) error {
	q.deleted = profileRef
	return q.deleteErr
}

func (q *fakeQuerier) SetTenantLimitProfile(_ context.Context, arg db.SetTenantLimitProfileParams) (db.TenantLimitProfile, error) {
	q.assigned = &arg
	return db.TenantLimitProfile{}, q.assignErr
}

func (q *fakeQuerier) UpsertTenantLimitOverrides(_ context.Context, arg db.UpsertTenantLimitOverridesParams) (db.TenantLimitOverride, error) {
	q.overrideArgs = &arg
	return q.overrideRow, q.overrideErr
}

func (q *fakeQuerier) DeleteTenantLimitOverrides(context.Context, uuid.UUID) error {
	q.overridesDel = true
	return q.overridesErr
}

func newTestService(t *testing.T, store *fakeStore, q *fakeQuerier) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: store, Tx: fakeTx{q: q}})
	require.NoError(t, err)
	return svc
}

func TestCreateProfileRejectsDefaultWithoutActive(t *testing.T) {
	q := &fakeQuerier{}
	svc := newTestService(t, &fakeStore{}, q)

	_, err := svc.CreateProfile(context.Background(), profileInput{
		ProfileRef: "standard", DisplayName: "Standard", IsActive: false, IsDefault: true,
	})

	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Nil(t, q.created)
}

func TestCreateProfileRejectsInvalidReference(t *testing.T) {
	q := &fakeQuerier{}
	svc := newTestService(t, &fakeStore{}, q)

	_, err := svc.CreateProfile(context.Background(), profileInput{
		ProfileRef: "not a ref", DisplayName: "Standard", IsActive: true,
	})

	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Nil(t, q.created)
}

func TestCreateProfileAppliesDefaults(t *testing.T) {
	profileID := uuid.New()
	q := &fakeQuerier{profileID: profileID, current: db.GetLimitProfileWithLimitsByRefRow{ProfileID: profileID, ProfileRef: "standard"}}
	svc := newTestService(t, &fakeStore{}, q)

	row, err := svc.CreateProfile(context.Background(), profileInput{
		ProfileRef: " standard ", DisplayName: " Standard ", IsActive: true,
	})

	require.NoError(t, err)
	assert.Equal(t, profileID, row.ProfileID)
	require.NotNil(t, q.created)
	assert.Equal(t, "standard", q.created.ProfileRef)
	assert.Equal(t, "Standard", q.created.DisplayName)
	require.NotNil(t, q.limitParams)
	assert.Equal(t, profileID, q.limitParams.ProfileID)
	assert.EqualValues(t, -1, q.limitParams.MaxDomains)
	assert.EqualValues(t, maxScriptSourceBytes, q.limitParams.MaxScriptSourceBytes)
	assert.EqualValues(t, 25, q.limitParams.MaxRecipientSets)
}

func TestCreateProfileMapsDuplicateToConflict(t *testing.T) {
	q := &fakeQuerier{createErr: &pgconn.PgError{Code: "23505"}}
	svc := newTestService(t, &fakeStore{}, q)

	_, err := svc.CreateProfile(context.Background(), profileInput{
		ProfileRef: "standard", DisplayName: "Standard", IsActive: true,
	})

	require.ErrorIs(t, err, ErrProfileConflict)
}

func TestUpdateProfileDefaultMustRemain(t *testing.T) {
	q := &fakeQuerier{current: db.GetLimitProfileWithLimitsByRefRow{
		ProfileID: uuid.New(), ProfileRef: "standard", IsActive: true, IsDefault: true,
	}}
	svc := newTestService(t, &fakeStore{}, q)

	_, err := svc.UpdateProfile(context.Background(), "standard", profileUpdate{
		DisplayName: "Standard", IsActive: true, IsDefault: false,
	})

	require.ErrorIs(t, err, ErrDefaultProfile)
	assert.Nil(t, q.updated)
}

func TestUpdateProfileRejectsInactiveDefault(t *testing.T) {
	q := &fakeQuerier{}
	svc := newTestService(t, &fakeStore{}, q)

	_, err := svc.UpdateProfile(context.Background(), "standard", profileUpdate{
		DisplayName: "Standard", IsActive: false, IsDefault: true,
	})

	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Nil(t, q.updated)
}

func TestUpdateProfileMergesPatchIntoCurrentLimits(t *testing.T) {
	profileID := uuid.New()
	q := &fakeQuerier{current: db.GetLimitProfileWithLimitsByRefRow{
		ProfileID: profileID, ProfileRef: "standard", IsActive: true,
		MaxDomains: 3, MaxScriptSourceBytes: 1000, MaxRecipientSets: 9,
	}}
	svc := newTestService(t, &fakeStore{}, q)

	_, err := svc.UpdateProfile(context.Background(), "standard", profileUpdate{
		DisplayName: "Standard", IsActive: true, Limits: limitPatch{MaxDomains: int32p(5)},
	})

	require.NoError(t, err)
	require.NotNil(t, q.limitParams)
	assert.EqualValues(t, 5, q.limitParams.MaxDomains)
	assert.EqualValues(t, 1000, q.limitParams.MaxScriptSourceBytes)
	assert.EqualValues(t, 9, q.limitParams.MaxRecipientSets)
}

func TestDeleteProfileRejectsDefault(t *testing.T) {
	q := &fakeQuerier{current: db.GetLimitProfileWithLimitsByRefRow{ProfileRef: "standard", IsDefault: true}}
	svc := newTestService(t, &fakeStore{}, q)

	err := svc.DeleteProfile(context.Background(), "standard")

	require.ErrorIs(t, err, ErrDefaultProfileDelete)
	assert.Empty(t, q.deleted)
}

func TestDeleteProfileRejectsAssigned(t *testing.T) {
	q := &fakeQuerier{
		current:   db.GetLimitProfileWithLimitsByRefRow{ProfileRef: "standard"},
		deleteErr: &pgconn.PgError{Code: "23503"},
	}
	svc := newTestService(t, &fakeStore{}, q)

	err := svc.DeleteProfile(context.Background(), "standard")

	require.ErrorIs(t, err, ErrProfileAssigned)
}

func TestAssignProfileRejectsInactive(t *testing.T) {
	store := &fakeStore{
		tenantRow:   db.Tenant{ID: uuid.New(), Slug: "acme"},
		profileRows: map[string]db.LimitProfile{"standard": {ID: uuid.New(), ProfileRef: "standard", IsActive: false}},
	}
	svc := newTestService(t, store, &fakeQuerier{})

	_, err := svc.AssignProfile(context.Background(), "acme", "standard")

	require.ErrorIs(t, err, ErrProfileInactive)
}

func TestAssignProfileRejectsUnknownTenant(t *testing.T) {
	store := &fakeStore{tenantErr: pgx.ErrNoRows}
	svc := newTestService(t, store, &fakeQuerier{})

	_, err := svc.AssignProfile(context.Background(), "missing", "standard")

	require.ErrorIs(t, err, ErrAssignmentNotFound)
}

func TestAssignProfileSetsAndReturnsQuotas(t *testing.T) {
	tenantID := uuid.New()
	store := &fakeStore{
		tenantRow:   db.Tenant{ID: tenantID, Slug: "acme"},
		profileRows: map[string]db.LimitProfile{"standard": {ID: uuid.New(), ProfileRef: "standard", IsActive: true}},
		effective:   db.GetEffectiveTenantQuotasRow{ProfileRef: "standard", MaxDomains: 1},
		usage:       db.GetTenantQuotaUsageRow{Domains: 2},
	}
	q := &fakeQuerier{}
	svc := newTestService(t, store, q)

	view, err := svc.AssignProfile(context.Background(), "acme", "standard")

	require.NoError(t, err)
	require.NotNil(t, q.assigned)
	assert.Equal(t, tenantID, q.assigned.TenantID)
	assert.Equal(t, "standard", q.assigned.ProfileRef)
	assert.Equal(t, "standard", view.Effective.ProfileRef)
	assert.True(t, view.OverLimit["max_domains"])
}

func TestOverridesEmptyWhenAbsent(t *testing.T) {
	tenantID := uuid.New()
	store := &fakeStore{
		tenantRow:    db.Tenant{ID: tenantID, Slug: "acme"},
		overridesErr: pgx.ErrNoRows,
	}
	svc := newTestService(t, store, &fakeQuerier{})

	overrides, err := svc.Overrides(context.Background(), "acme")

	require.NoError(t, err)
	assert.Equal(t, tenantID, overrides.TenantID)
	assert.Nil(t, overrides.Limits.MaxDomains)
}

func TestPutOverridesValidatesBeforeWriting(t *testing.T) {
	store := &fakeStore{tenantRow: db.Tenant{ID: uuid.New(), Slug: "acme"}}
	q := &fakeQuerier{}
	svc := newTestService(t, store, q)

	_, err := svc.PutOverrides(context.Background(), "acme", limitPatch{MaxDomains: int32p(-2)})

	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Nil(t, q.overrideArgs)
}

func TestPutOverridesReturnsStoredValues(t *testing.T) {
	tenantID := uuid.New()
	store := &fakeStore{tenantRow: db.Tenant{ID: tenantID, Slug: "acme"}}
	q := &fakeQuerier{overrideRow: db.TenantLimitOverride{TenantID: tenantID, MaxDomains: int32p(5)}}
	svc := newTestService(t, store, q)

	overrides, err := svc.PutOverrides(context.Background(), "acme", limitPatch{MaxDomains: int32p(5)})

	require.NoError(t, err)
	require.NotNil(t, q.overrideArgs)
	assert.Equal(t, tenantID, q.overrideArgs.TenantID)
	require.NotNil(t, overrides.Limits.MaxDomains)
	assert.EqualValues(t, 5, *overrides.Limits.MaxDomains)
}

func TestOverridesForUnknownTenantIsNotFound(t *testing.T) {
	store := &fakeStore{tenantErr: pgx.ErrNoRows}
	svc := newTestService(t, store, &fakeQuerier{})

	_, err := svc.Overrides(context.Background(), "missing")

	require.ErrorIs(t, err, tenant.ErrNotFound)
}
