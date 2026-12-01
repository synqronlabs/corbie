package audit

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// fakeStore answers the operations a test exercises and records what the service asked it.
type fakeStore struct {
	auditQuery string
	auditArgs  any
	auditRows  []db.AuditLog
	auditErr   error

	outcomeArgs *db.ListMTARecipientOutcomesByTenantParams
	outcomeRows []db.MtaRecipientOutcome
	outcomeErr  error

	poolArgs *db.ListDedicatedIPPoolsByTenantParams
	poolRows []db.ListDedicatedIPPoolsByTenantRow
	poolErr  error

	searchArgs  *db.SearchTenantResourcesParams
	searchRows  []db.SearchTenantResourcesRow
	searchErr   error
	searchCalls int
}

func (f *fakeStore) ListAuditLogByTenant(_ context.Context, arg db.ListAuditLogByTenantParams) ([]db.AuditLog, error) {
	f.auditQuery, f.auditArgs = "unfiltered", arg
	return f.auditRows, f.auditErr
}

func (f *fakeStore) ListAuditLogByTenantReverse(_ context.Context, arg db.ListAuditLogByTenantReverseParams) ([]db.AuditLog, error) {
	f.auditQuery, f.auditArgs = "reverse", arg
	return f.auditRows, f.auditErr
}

func (f *fakeStore) ListFilteredAuditLogByTenant(_ context.Context, arg db.ListFilteredAuditLogByTenantParams) ([]db.AuditLog, error) {
	f.auditQuery, f.auditArgs = "filtered", arg
	return f.auditRows, f.auditErr
}

func (f *fakeStore) ListFilteredAuditLogByTenantReverse(_ context.Context, arg db.ListFilteredAuditLogByTenantReverseParams) ([]db.AuditLog, error) {
	f.auditQuery, f.auditArgs = "filtered-reverse", arg
	return f.auditRows, f.auditErr
}

func (f *fakeStore) ListMTARecipientOutcomesByTenant(_ context.Context, arg db.ListMTARecipientOutcomesByTenantParams) ([]db.MtaRecipientOutcome, error) {
	f.outcomeArgs = &arg
	return f.outcomeRows, f.outcomeErr
}

func (f *fakeStore) ListDedicatedIPPoolsByTenant(_ context.Context, arg db.ListDedicatedIPPoolsByTenantParams) ([]db.ListDedicatedIPPoolsByTenantRow, error) {
	f.poolArgs = &arg
	return f.poolRows, f.poolErr
}

func (f *fakeStore) SearchTenantResources(_ context.Context, arg db.SearchTenantResourcesParams) ([]db.SearchTenantResourcesRow, error) {
	f.searchCalls++
	f.searchArgs = &arg
	return f.searchRows, f.searchErr
}

func newTestService(t *testing.T, store Store) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: store})
	require.NoError(t, err)
	return svc
}

func TestListAuditChoosesTheQueryForTheFilterAndDirection(t *testing.T) {
	created := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	cursor := []string{created.Format(time.RFC3339Nano), uuid.New().String()}
	active := Filter{ActorKind: ptr("human")}

	tests := []struct {
		name   string
		filter Filter
		page   api.Page
		want   string
	}{
		{name: "unfiltered forward", page: api.Page{Size: 10, Cursor: cursor}, want: "unfiltered"},
		{name: "unfiltered reverse", page: api.Page{Size: 10, Cursor: cursor, Reverse: true}, want: "reverse"},
		{name: "filtered forward", filter: active, page: api.Page{Size: 10, Cursor: cursor}, want: "filtered"},
		{name: "filtered reverse", filter: active, page: api.Page{Size: 10, Cursor: cursor, Reverse: true}, want: "filtered-reverse"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			store := &fakeStore{}
			svc := newTestService(t, store)

			_, err := svc.ListAudit(context.Background(), tenant.Tenant{ID: uuid.New()}, test.filter, test.page)
			require.NoError(t, err)
			assert.Equal(t, test.want, store.auditQuery)
		})
	}
}

func TestListAuditScopesByWorkspaceFilterAndCursor(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}
	created := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	id := uuid.New()
	actorID := "user:6f0f"
	page := api.Page{Size: 10, Cursor: []string{created.Format(time.RFC3339Nano), id.String()}}

	_, err := svc.ListAudit(context.Background(), workspace, Filter{ActorID: &actorID}, page)
	require.NoError(t, err)

	args, ok := store.auditArgs.(db.ListFilteredAuditLogByTenantParams)
	require.True(t, ok)
	assert.Equal(t, api.PgUUID(&workspace.ID), args.TenantID)
	require.NotNil(t, args.ActorID)
	assert.Equal(t, actorID, *args.ActorID)
	assert.True(t, args.HasCursor)
	assert.Equal(t, created, args.AfterCreatedAt.Time)
	assert.Equal(t, id, args.AfterID)
	assert.Equal(t, int32(11), args.Limit)
}

func TestListAuditRefusesAnInvalidFilterBeforeQuerying(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)

	_, err := svc.ListAudit(context.Background(), tenant.Tenant{ID: uuid.New()}, Filter{Status: ptr("maybe")}, api.Page{Size: 10})
	require.ErrorIs(t, err, ErrInvalidFilter)
	assert.Empty(t, store.auditQuery, "no query runs for a refused filter")
}

func TestListInboundOutcomesScopesByWorkspaceListenerAndCursor(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}
	listenerID := uuid.New()
	created := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	id := uuid.New()
	page := api.Page{Size: 10, Cursor: []string{created.Format(time.RFC3339Nano), id.String()}}

	_, err := svc.ListInboundOutcomes(context.Background(), workspace, &listenerID, page)
	require.NoError(t, err)

	args := store.outcomeArgs
	require.NotNil(t, args)
	assert.Equal(t, workspace.ID, args.TenantID)
	assert.True(t, args.ListenerID.Valid)
	assert.Equal(t, listenerID, uuid.UUID(args.ListenerID.Bytes))
	assert.True(t, args.BeforeCreatedAt.Valid)
	assert.Equal(t, created, args.BeforeCreatedAt.Time)
	assert.True(t, args.BeforeID.Valid)
	assert.Equal(t, id, uuid.UUID(args.BeforeID.Bytes))
	assert.Equal(t, int32(11), args.PageSize)
}

func TestListDedicatedIPPoolsScopesByWorkspaceAndCursor(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}
	id := uuid.New()

	_, err := svc.ListDedicatedIPPools(context.Background(), workspace, api.Page{Size: 10})
	require.NoError(t, err)
	require.NotNil(t, store.poolArgs)
	assert.Equal(t, workspace.ID, store.poolArgs.TenantID)
	assert.False(t, store.poolArgs.HasCursor)

	_, err = svc.ListDedicatedIPPools(context.Background(), workspace, api.Page{Size: 10, Cursor: []string{"Pool B", id.String()}})
	require.NoError(t, err)
	assert.True(t, store.poolArgs.HasCursor)
	assert.Equal(t, "Pool B", store.poolArgs.AfterName)
	assert.Equal(t, id, store.poolArgs.AfterID)
	assert.Equal(t, int32(11), store.poolArgs.Limit)
}

func TestSearchScopesByWorkspaceAndNormalizesTheQuery(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)
	workspace := tenant.Tenant{ID: uuid.New()}
	page := api.Page{Size: 10, Cursor: []string{"1", "example.test", "domain", "resource-id"}}

	_, err := svc.Search(context.Background(), workspace, " Example ", []string{"domain"}, page)
	require.NoError(t, err)

	args := store.searchArgs
	require.NotNil(t, args)
	assert.Equal(t, workspace.ID, args.TenantID)
	assert.Equal(t, "example", args.Query)
	assert.Equal(t, []string{"domain"}, args.ResourceTypes)
	assert.True(t, args.HasCursor)
	assert.Equal(t, int32(1), args.AfterRelevance)
	assert.Equal(t, "example.test", args.AfterLabel)
	assert.Equal(t, "domain", args.AfterResourceType)
	assert.Equal(t, "resource-id", args.AfterResourceID)
	assert.Equal(t, int32(11), args.Limit)
}

func TestSearchWithNoAllowedTypesSkipsTheQuery(t *testing.T) {
	store := &fakeStore{}
	svc := newTestService(t, store)

	rows, err := svc.Search(context.Background(), tenant.Tenant{ID: uuid.New()}, "example", nil, api.Page{Size: 10})
	require.NoError(t, err)
	assert.Empty(t, rows)
	assert.Zero(t, store.searchCalls)
}

func TestListInboundOutcomesMapsAStoreFailure(t *testing.T) {
	readErr := errors.New("read failed")
	store := &fakeStore{outcomeErr: readErr}
	svc := newTestService(t, store)

	_, err := svc.ListInboundOutcomes(context.Background(), tenant.Tenant{ID: uuid.New()}, nil, api.Page{Size: 10})
	require.Error(t, err)
	require.ErrorIs(t, err, readErr)
}
