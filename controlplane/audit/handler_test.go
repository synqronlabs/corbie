package audit

import (
	"context"
	"log/slog"
	"testing"
	"time"

	googleuuid "github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

func TestAuditToAPI(t *testing.T) {
	created := time.Date(2026, time.March, 1, 12, 0, 0, 123456789, time.UTC)
	tenantID, resourceID := googleuuid.New(), "example.test"
	row := db.AuditLog{
		ID: googleuuid.New(), TenantID: pgtype.UUID{Bytes: tenantID, Valid: true},
		ActorID: "user:6f0f", ActorKind: identity.AuditHuman, Action: "domain.create",
		ResourceType: "domain", ResourceID: &resourceID, Status: auditSuccess,
		Details:   []byte(`{"http_status":201,"method":"POST"}`),
		CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
	}

	got := auditToAPI(row)

	assert.Equal(t, row.ID.String(), got.ID.String())
	require.True(t, got.TenantID.Set)
	assert.Equal(t, tenantID.String(), got.TenantID.Value.String())
	assert.Equal(t, "user:6f0f", got.ActorID)
	assert.Equal(t, gen.AuditLogActorKindHuman, got.ActorKind)
	assert.Equal(t, "domain.create", got.Action)
	assert.Equal(t, "domain", got.ResourceType)
	require.True(t, got.ResourceID.Set)
	assert.Equal(t, resourceID, got.ResourceID.Value)
	assert.Equal(t, gen.AuditLogStatusSuccess, got.Status)
	assert.Equal(t, created, got.CreatedAt)
	require.Len(t, got.Details, 2)
	assert.Equal(t, "201", string(got.Details["http_status"]))
	assert.Equal(t, `"POST"`, string(got.Details["method"]))
}

func TestAuditToAPIWithoutOptionalFields(t *testing.T) {
	got := auditToAPI(db.AuditLog{ID: googleuuid.New(), ActorKind: identity.AuditSystem, Status: auditFailure})

	assert.False(t, got.TenantID.Set)
	assert.False(t, got.ResourceID.Set)
	assert.NotNil(t, got.Details, "details are always an object")
	assert.Empty(t, got.Details)
}

func TestAuditDetailsFallBackToAnEmptyObject(t *testing.T) {
	for _, raw := range [][]byte{nil, []byte("[]"), []byte("not json")} {
		details := auditDetails(raw)
		assert.NotNil(t, details)
		assert.Empty(t, details)
	}
}

func TestOutcomeToAPI(t *testing.T) {
	created := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	revision := googleuuid.New()
	row := db.MtaRecipientOutcome{
		ID: googleuuid.New(), ListenerID: googleuuid.New(), MessageRef: "message-ref",
		RecipientOrdinal: 2, RecipientDomain: "example.test", UsedListenerDefault: true,
		TerminalAction: "REJECT", Disposition: "mixed_suppressed", SmtpStatusCode: 550,
		EnhancedStatusCode: "5.7.1", AuditReason: "policy", CreatedAt: created,
		ScriptRevisionID: pgtype.UUID{Bytes: revision, Valid: true},
	}

	got := outcomeToAPI(row)

	assert.Equal(t, row.ID.String(), got.ID.String())
	assert.Equal(t, row.ListenerID.String(), got.ListenerID.String())
	assert.Equal(t, "message-ref", got.MessageRef)
	assert.Equal(t, int32(2), got.RecipientOrdinal)
	assert.Equal(t, "example.test", got.RecipientDomain)
	assert.True(t, got.UsedListenerDefault)
	assert.Equal(t, gen.InboundRoutingOutcomeTerminalActionREJECT, got.TerminalAction)
	assert.Equal(t, gen.InboundRoutingOutcomeDispositionMixedSuppressed, got.Disposition)
	assert.Equal(t, int32(550), got.SMTPStatusCode)
	assert.Equal(t, "5.7.1", got.EnhancedStatusCode)
	assert.Equal(t, "policy", got.AuditReason)
	assert.Equal(t, created, got.CreatedAt)
	require.True(t, got.ScriptRevisionID.Set)
	assert.Equal(t, revision.String(), got.ScriptRevisionID.Value.String())
}

func TestOutcomeToAPIWithoutAScriptRevision(t *testing.T) {
	got := outcomeToAPI(db.MtaRecipientOutcome{ID: googleuuid.New(), CreatedAt: time.Now()})
	assert.False(t, got.ScriptRevisionID.Set)
}

func TestPoolToAPI(t *testing.T) {
	id := googleuuid.New()
	got := poolToAPI(db.ListDedicatedIPPoolsByTenantRow{
		ID: id, Name: "Dedicated outbound", StreamType: "transactional", Ref: "dedicated-outbound",
	})

	assert.Equal(t, id.String(), got.ID.String())
	assert.Equal(t, "Dedicated outbound", got.Name)
	assert.Equal(t, gen.TenantDedicatedIPPoolStreamTypeTransactional, got.StreamType)
	assert.Equal(t, "dedicated-outbound", got.Ref)
}

func TestSearchToAPI(t *testing.T) {
	parent := googleuuid.New().String()
	got := searchToAPI(db.SearchTenantResourcesRow{
		ResourceType: "listener_credential", ResourceID: googleuuid.New().String(),
		ParentResourceID: &parent, Label: "submission", Reference: "submission",
		Description: "Listener credential",
	})

	assert.Equal(t, gen.TenantSearchResourceTypeListenerCredential, got.ResourceType)
	assert.Equal(t, "submission", got.Label)
	require.True(t, got.ParentResourceID.Set)
	assert.Equal(t, parent, got.ParentResourceID.Value)

	withoutParent := searchToAPI(db.SearchTenantResourcesRow{ResourceType: "domain"})
	assert.False(t, withoutParent.ParentResourceID.Set)
}

// newTestHandler returns a handler over store that maps failures with the resource's table.
func newTestHandler(t *testing.T, store Store) *Handler {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors, api.IdentityErrors)
	require.NoError(t, err)
	return NewHandler(newTestService(t, store), errs)
}

// searchContext is a request in workspace with the principal's authority.
func searchContext(workspace tenant.Tenant, principal identity.Principal) context.Context {
	ctx := tenant.WithTenant(context.Background(), workspace)
	return identity.WithPrincipal(ctx, principal)
}

func TestSearchHandlerNarrowsTypesToTheAllowList(t *testing.T) {
	store := &fakeStore{}
	handler := newTestHandler(t, store)
	workspace := tenant.Tenant{ID: googleuuid.New()}
	principal := identity.Principal{Scopes: identity.Scopes(identity.RoleOperator)}

	res, err := handler.SearchTenantResources(searchContext(workspace, principal), gen.SearchTenantResourcesParams{
		Q: " Example ", Types: []gen.TenantSearchResourceType{
			gen.TenantSearchResourceTypeListener, gen.TenantSearchResourceTypeDomain,
		},
	})
	require.NoError(t, err)

	ok, isOK := res.(*gen.SearchTenantResourcesOKHeaders)
	require.True(t, isOK)
	assert.NotNil(t, ok.Response, "a list is [] rather than null")
	assert.Empty(t, ok.Response)
	require.NotNil(t, store.searchArgs)
	assert.Equal(t, []string{"domain", "listener"}, store.searchArgs.ResourceTypes)
	assert.Equal(t, "example", store.searchArgs.Query)
	assert.Equal(t, workspace.ID, store.searchArgs.TenantID)
}

func TestSearchHandlerOmitsTypesTheCallerCannotRead(t *testing.T) {
	store := &fakeStore{}
	handler := newTestHandler(t, store)
	workspace := tenant.Tenant{ID: googleuuid.New()}
	principal := identity.Principal{Scopes: []string{"listeners.read"}}

	res, err := handler.SearchTenantResources(searchContext(workspace, principal), gen.SearchTenantResourcesParams{
		Q: "example", Types: []gen.TenantSearchResourceType{
			gen.TenantSearchResourceTypeDomain, gen.TenantSearchResourceTypeListener,
		},
	})
	require.NoError(t, err)

	_, isOK := res.(*gen.SearchTenantResourcesOKHeaders)
	require.True(t, isOK)
	require.NotNil(t, store.searchArgs)
	assert.Equal(t, []string{"listener"}, store.searchArgs.ResourceTypes)
}

func TestSearchHandlerSkipsTheQueryWithNoAllowedTypes(t *testing.T) {
	store := &fakeStore{}
	handler := newTestHandler(t, store)
	workspace := tenant.Tenant{ID: googleuuid.New()}
	principal := identity.Principal{Scopes: []string{"listeners.read"}}

	res, err := handler.SearchTenantResources(searchContext(workspace, principal), gen.SearchTenantResourcesParams{
		Q: "example", Types: []gen.TenantSearchResourceType{gen.TenantSearchResourceTypeDomain},
	})
	require.NoError(t, err)

	ok, isOK := res.(*gen.SearchTenantResourcesOKHeaders)
	require.True(t, isOK)
	assert.NotNil(t, ok.Response)
	assert.Empty(t, ok.Response)
	assert.Zero(t, store.searchCalls)
}

func TestSearchHandlerWithoutAPrincipalIsForbidden(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{})
	workspace := tenant.Tenant{ID: googleuuid.New()}

	res, err := handler.SearchTenantResources(tenant.WithTenant(context.Background(), workspace), gen.SearchTenantResourcesParams{Q: "example"})
	require.NoError(t, err)

	forbidden, isForbidden := res.(*gen.ForbiddenHeaders)
	require.True(t, isForbidden)
	assert.Equal(t, "forbidden", forbidden.Response.Code)
}

func TestSearchHandlerRefusesAShortQuery(t *testing.T) {
	handler := newTestHandler(t, &fakeStore{})
	workspace := tenant.Tenant{ID: googleuuid.New()}
	principal := identity.Principal{Scopes: identity.Scopes(identity.RoleOwner)}

	res, err := handler.SearchTenantResources(searchContext(workspace, principal), gen.SearchTenantResourcesParams{Q: "   "})
	require.NoError(t, err)

	badRequest, isBadRequest := res.(*gen.BadRequestHeaders)
	require.True(t, isBadRequest)
	assert.Equal(t, "invalid_request", badRequest.Response.Code)
}

func TestListAuditLogHandlerPaginates(t *testing.T) {
	created := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	store := &fakeStore{auditRows: []db.AuditLog{
		{ID: googleuuid.New(), ActorKind: identity.AuditHuman, Status: auditSuccess, CreatedAt: pgtype.Timestamptz{Time: created, Valid: true}},
		{ID: googleuuid.New(), ActorKind: identity.AuditSystem, Status: auditFailure, CreatedAt: pgtype.Timestamptz{Time: created.Add(-time.Minute), Valid: true}},
		{ID: googleuuid.New(), ActorKind: identity.AuditHuman, Status: auditSuccess, CreatedAt: pgtype.Timestamptz{Time: created.Add(-2 * time.Minute), Valid: true}},
	}}
	handler := newTestHandler(t, store)
	workspace := tenant.Tenant{ID: googleuuid.New()}

	res, err := handler.ListAuditLog(tenant.WithTenant(context.Background(), workspace), gen.ListAuditLogParams{PageSize: gen.NewOptInt(2)})
	require.NoError(t, err)

	ok, isOK := res.(*gen.ListAuditLogOKHeaders)
	require.True(t, isOK)
	assert.Len(t, ok.Response, 2)
	assert.True(t, ok.XNextPageToken.Set)
	assert.True(t, ok.XLastPageToken.Set)
	assert.False(t, ok.XPreviousPageToken.Set)
	args, isFiltered := store.auditArgs.(db.ListAuditLogByTenantParams)
	require.True(t, isFiltered)
	assert.Equal(t, api.PgUUID(&workspace.ID), args.TenantID)
	assert.Equal(t, int32(3), args.Limit)
}

func TestListInboundRoutingOutcomesHandlerPaginates(t *testing.T) {
	created := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	store := &fakeStore{outcomeRows: []db.MtaRecipientOutcome{
		{ID: googleuuid.New(), ListenerID: googleuuid.New(), CreatedAt: created},
		{ID: googleuuid.New(), ListenerID: googleuuid.New(), CreatedAt: created.Add(-time.Minute)},
		{ID: googleuuid.New(), ListenerID: googleuuid.New(), CreatedAt: created.Add(-2 * time.Minute)},
	}}
	handler := newTestHandler(t, store)
	workspace := tenant.Tenant{ID: googleuuid.New()}

	res, err := handler.ListInboundRoutingOutcomes(tenant.WithTenant(context.Background(), workspace), gen.ListInboundRoutingOutcomesParams{PageSize: gen.NewOptInt(2)})
	require.NoError(t, err)

	ok, isOK := res.(*gen.ListInboundRoutingOutcomesOKHeaders)
	require.True(t, isOK)
	assert.Len(t, ok.Response, 2)
	assert.True(t, ok.XNextPageToken.Set)
	require.NotNil(t, store.outcomeArgs)
	assert.Equal(t, workspace.ID, store.outcomeArgs.TenantID)
	assert.Equal(t, int32(3), store.outcomeArgs.PageSize)
}

func TestListTenantDedicatedIPPoolsHandlerMaps(t *testing.T) {
	poolID := googleuuid.New()
	store := &fakeStore{poolRows: []db.ListDedicatedIPPoolsByTenantRow{
		{ID: poolID, Name: "Dedicated outbound", StreamType: "marketing", Ref: "dedicated-outbound"},
	}}
	handler := newTestHandler(t, store)
	workspace := tenant.Tenant{ID: googleuuid.New()}

	res, err := handler.ListTenantDedicatedIPPools(tenant.WithTenant(context.Background(), workspace), gen.ListTenantDedicatedIPPoolsParams{})
	require.NoError(t, err)

	ok, isOK := res.(*gen.ListTenantDedicatedIPPoolsOKHeaders)
	require.True(t, isOK)
	require.Len(t, ok.Response, 1)
	assert.Equal(t, poolID.String(), ok.Response[0].ID.String())
	assert.Equal(t, "Dedicated outbound", ok.Response[0].Name)
	assert.Equal(t, gen.TenantDedicatedIPPoolStreamTypeMarketing, ok.Response[0].StreamType)
	assert.Equal(t, "dedicated-outbound", ok.Response[0].Ref)
	assert.False(t, ok.XNextPageToken.Set)
	require.NotNil(t, store.poolArgs)
	assert.Equal(t, workspace.ID, store.poolArgs.TenantID)
}
