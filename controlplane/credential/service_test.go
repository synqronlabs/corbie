package credential

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	stduuid "uuid"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/credentials"
	"corbie.sh/egresspool"
	"corbie.sh/mail/mailfacts"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

// txRunner runs a transaction closure against the same mock querier so the create path can be
// exercised without a database.
type txRunner struct{ queries db.Querier }

// RunInTx implements api.TxRunner.
func (r txRunner) RunInTx(_ context.Context, fn func(db.Querier) error) error {
	return fn(r.queries)
}

func newTestService(t *testing.T, queries db.Querier) *Service {
	t.Helper()
	svc, err := NewService(Options{Store: queries, Tx: txRunner{queries: queries}})
	require.NoError(t, err)
	return svc
}

// expectCreate sets up the reads every create passes before it inserts: the workspace lock, the
// listener, and unlimited quotas.
func expectCreate(q *dbmocks.MockQuerier, tenantID, listenerID uuid.UUID, listener db.Listener) {
	q.EXPECT().LockTenantForCredentialCreate(mock.Anything, tenantID).Return(tenantID, nil).Once()
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID}).Return(listener, nil).Once()
	q.EXPECT().GetEffectiveTenantQuotas(mock.Anything, tenantID).
		Return(db.GetEffectiveTenantQuotasRow{MaxListenerCredentials: -1, MaxListenerCredentialsPerListener: -1}, nil).Once()
	q.EXPECT().GetTenantQuotaUsage(mock.Anything, tenantID).Return(db.GetTenantQuotaUsageRow{}, nil).Once()
	q.EXPECT().CountListenerCredentialsByListener(mock.Anything, listenerID).Return(int64(0), nil).Once()
}

func TestCreateIssuesASecretShownOnceAndStoresOnlyItsHash(t *testing.T) {
	for _, listenerType := range []string{mailfacts.ListenerSubmission, mailfacts.ListenerMTA} {
		t.Run(listenerType, func(t *testing.T) {
			q := dbmocks.NewMockQuerier(t)
			tenantID, listenerID, credentialID := uuid.New(), uuid.New(), uuid.New()
			listener := db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType, StreamType: egresspool.StreamTypeTransactional}
			expectCreate(q, tenantID, listenerID, listener)

			var stored db.CreateListenerCredentialParams
			q.EXPECT().CreateListenerCredential(mock.Anything, mock.AnythingOfType("db.CreateListenerCredentialParams")).
				Run(func(_ context.Context, arg db.CreateListenerCredentialParams) { stored = arg }).
				Return(db.ListenerCredential{
					ID: credentialID, TenantID: tenantID, ListenerID: listenerID,
				}, nil).Once()

			issued, err := newTestService(t, q).Create(context.Background(), tenant.Tenant{ID: tenantID}, listenerID)
			require.NoError(t, err)

			assert.Equal(t, credentialID, issued.Credential.ID)
			assert.Equal(t, listenerID, issued.Credential.ListenerID)
			assert.Equal(t, tenantID, issued.Credential.TenantID)
			assert.NotEmpty(t, issued.Secret)
			assert.NotEqual(t, issued.Secret, stored.SecretHash, "the plaintext secret is never stored")

			// The stored value verifies the secret the caller received, and the username fits the
			// contract's 20-character limit.
			verified, err := credentials.Verify(issued.Secret, stored.SecretHash)
			require.NoError(t, err)
			assert.True(t, verified)
			assert.True(t, strings.HasPrefix(stored.Username, "crb_tx_"))
			assert.LessOrEqual(t, len(stored.Username), 20)
		})
	}
}

func TestCreateRejectsListenersThatCannotCarryACredential(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID := uuid.New(), uuid.New()
	listener := db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: "forwarding", StreamType: egresspool.StreamTypeTransactional}
	q.EXPECT().LockTenantForCredentialCreate(mock.Anything, tenantID).Return(tenantID, nil).Once()
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID}).Return(listener, nil).Once()

	_, err := newTestService(t, q).Create(context.Background(), tenant.Tenant{ID: tenantID}, listenerID)
	require.ErrorIs(t, err, ErrListenerType)
	// The credential surface reports its own rule, not another resource's listener-type rule.
	assert.Contains(t, err.Error(), "listener credentials require")
}

func TestCreateMapsForeignOrMissingListenerToNotFound(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID := uuid.New(), uuid.New()
	q.EXPECT().LockTenantForCredentialCreate(mock.Anything, tenantID).Return(tenantID, nil).Once()
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID}).
		Return(db.Listener{}, pgx.ErrNoRows).Once()

	_, err := newTestService(t, q).Create(context.Background(), tenant.Tenant{ID: tenantID}, listenerID)
	assert.ErrorIs(t, err, ErrListenerNotFound)
}

func TestCreateRetriesAUsernameCollision(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID := uuid.New(), uuid.New()
	listener := db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: mailfacts.ListenerSubmission, StreamType: egresspool.StreamTypeMarketing}
	expectCreate(q, tenantID, listenerID, listener)

	var usernames []string
	q.EXPECT().CreateListenerCredential(mock.Anything, mock.AnythingOfType("db.CreateListenerCredentialParams")).
		Run(func(_ context.Context, arg db.CreateListenerCredentialParams) {
			usernames = append(usernames, arg.Username)
		}).
		Return(db.ListenerCredential{}, pgx.ErrNoRows).Once()
	q.EXPECT().CreateListenerCredential(mock.Anything, mock.AnythingOfType("db.CreateListenerCredentialParams")).
		Run(func(_ context.Context, arg db.CreateListenerCredentialParams) {
			usernames = append(usernames, arg.Username)
		}).
		Return(db.ListenerCredential{ID: uuid.New(), TenantID: tenantID, ListenerID: listenerID, Username: "crb_mk_taken"}, nil).Once()

	issued, err := newTestService(t, q).Create(context.Background(), tenant.Tenant{ID: tenantID}, listenerID)
	require.NoError(t, err)
	assert.NotEmpty(t, issued.Secret)
	require.Len(t, usernames, 2)
	assert.NotEqual(t, usernames[0], usernames[1])
	assert.True(t, strings.HasPrefix(usernames[1], "crb_mk_"))
}

func TestCreateStopsAfterTheLastUsernameAttempt(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID := uuid.New(), uuid.New()
	listener := db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: mailfacts.ListenerMTA, StreamType: egresspool.StreamTypeSystem}
	expectCreate(q, tenantID, listenerID, listener)
	q.EXPECT().CreateListenerCredential(mock.Anything, mock.AnythingOfType("db.CreateListenerCredentialParams")).
		Return(db.ListenerCredential{}, pgx.ErrNoRows).Times(usernameAttempts)

	_, err := newTestService(t, q).Create(context.Background(), tenant.Tenant{ID: tenantID}, listenerID)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exhausted username collision retries")
}

func TestCreateRefusesAWorkspaceAtItsCredentialQuota(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID := uuid.New(), uuid.New()
	listener := db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: mailfacts.ListenerSubmission, StreamType: egresspool.StreamTypeTransactional}
	q.EXPECT().LockTenantForCredentialCreate(mock.Anything, tenantID).Return(tenantID, nil).Once()
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID}).Return(listener, nil).Once()
	q.EXPECT().GetEffectiveTenantQuotas(mock.Anything, tenantID).
		Return(db.GetEffectiveTenantQuotasRow{MaxListenerCredentials: 3, MaxListenerCredentialsPerListener: -1}, nil).Once()
	q.EXPECT().GetTenantQuotaUsage(mock.Anything, tenantID).Return(db.GetTenantQuotaUsageRow{ListenerCredentials: 3}, nil).Once()

	_, err := newTestService(t, q).Create(context.Background(), tenant.Tenant{ID: tenantID}, listenerID)
	assert.ErrorIs(t, err, ErrQuotaExceeded)
}

func TestCreateRefusesAListenerAtItsCredentialQuota(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID := uuid.New(), uuid.New()
	listener := db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: mailfacts.ListenerSubmission, StreamType: egresspool.StreamTypeTransactional}
	q.EXPECT().LockTenantForCredentialCreate(mock.Anything, tenantID).Return(tenantID, nil).Once()
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID}).Return(listener, nil).Once()
	q.EXPECT().GetEffectiveTenantQuotas(mock.Anything, tenantID).
		Return(db.GetEffectiveTenantQuotasRow{MaxListenerCredentials: -1, MaxListenerCredentialsPerListener: 2}, nil).Once()
	q.EXPECT().GetTenantQuotaUsage(mock.Anything, tenantID).Return(db.GetTenantQuotaUsageRow{}, nil).Once()
	q.EXPECT().CountListenerCredentialsByListener(mock.Anything, listenerID).Return(int64(2), nil).Once()

	_, err := newTestService(t, q).Create(context.Background(), tenant.Tenant{ID: tenantID}, listenerID)
	assert.ErrorIs(t, err, ErrQuotaExceeded)
}

func TestExceedsTreatsANegativeLimitAsUnlimited(t *testing.T) {
	assert.False(t, exceeds(-1, 1_000_000))
	assert.False(t, exceeds(1, 0))
	assert.True(t, exceeds(1, 1))
	assert.True(t, exceeds(0, 0))
}

func TestDeleteMapsAnUnknownCredentialToNotFound(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID, credentialID := uuid.New(), uuid.New(), uuid.New()
	listener := db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: mailfacts.ListenerSubmission}
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID}).Return(listener, nil).Once()
	q.EXPECT().DeleteListenerCredentialByListener(mock.Anything, db.DeleteListenerCredentialByListenerParams{
		ID: credentialID, ListenerID: listenerID, TenantID: tenantID,
	}).Return(db.ListenerCredential{}, pgx.ErrNoRows).Once()

	err := newTestService(t, q).Delete(context.Background(), tenant.Tenant{ID: tenantID}, listenerID, credentialID)
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestDeleteMapsAForeignListenerToNotFound(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID := uuid.New(), uuid.New()
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID}).
		Return(db.Listener{}, pgx.ErrNoRows).Once()

	err := newTestService(t, q).Delete(context.Background(), tenant.Tenant{ID: tenantID}, listenerID, uuid.New())
	assert.ErrorIs(t, err, ErrListenerNotFound)
}

func TestHandlerMapsAnUnknownCredentialToNotFound(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID, credentialID := uuid.New(), uuid.New(), uuid.New()
	listener := db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: mailfacts.ListenerSubmission}
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID}).Return(listener, nil).Once()
	q.EXPECT().DeleteListenerCredentialByListener(mock.Anything, db.DeleteListenerCredentialByListenerParams{
		ID: credentialID, ListenerID: listenerID, TenantID: tenantID,
	}).Return(db.ListenerCredential{}, pgx.ErrNoRows).Once()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	handler := NewHandler(newTestService(t, q), errs)
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: tenantID})

	res, err := handler.DeleteListenerCredential(ctx, gen.DeleteListenerCredentialParams{
		Slug: "acme", ListenerID: stduuid.UUID(listenerID), CredentialID: stduuid.UUID(credentialID),
	})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok, "expected 404, got %T", res)
	assert.Equal(t, "listener_credential_not_found", notFound.Response.Code)
}

func TestListPagesByCredentialIDWithinTheListener(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	tenantID, listenerID := uuid.New(), uuid.New()
	listener := db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: mailfacts.ListenerMTA}
	q.EXPECT().GetListenerByTenant(mock.Anything, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID}).Return(listener, nil).Once()

	after := uuid.New()
	q.EXPECT().ListListenerCredentialsByListener(mock.Anything, db.ListListenerCredentialsByListenerParams{
		ListenerID: listenerID, TenantID: tenantID, HasCursor: true, AfterID: after, Limit: 3,
	}).Return([]db.ListenerCredential{{ID: uuid.New(), TenantID: tenantID, ListenerID: listenerID, Username: "crb_tx_abc"}}, nil).Once()

	page := api.Page{Size: 2, Cursor: []string{after.String()}}
	rows, err := newTestService(t, q).List(context.Background(), tenant.Tenant{ID: tenantID}, listenerID, page)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "crb_tx_abc", rows[0].Username)
}

func TestErrorsMapTheResourcesDomainErrors(t *testing.T) {
	byError := map[error]struct {
		status int
		code   string
	}{
		ErrListenerNotFound: {404, "listener_not_found"},
		ErrNotFound:         {404, "listener_credential_not_found"},
		ErrListenerType:     {422, "listener_type_invalid"},
		ErrQuotaExceeded:    {429, "listener_credential_quota_exceeded"},
	}
	for _, mapping := range Errors {
		want, ok := byError[mapping.Err]
		require.True(t, ok, "unexpected mapping for %v", mapping.Err)
		assert.Equal(t, want.status, mapping.Status)
		assert.Equal(t, want.code, mapping.Code)
		assert.NotEmpty(t, mapping.Detail)
	}
}

func TestStreamCodeCoversEveryListenerStreamAndFitsTheUsernameLimit(t *testing.T) {
	for _, streamType := range []string{egresspool.StreamTypeTransactional, egresspool.StreamTypeMarketing, egresspool.StreamTypeSystem} {
		code, err := streamCode(streamType)
		require.NoError(t, err)
		assert.LessOrEqual(t, len(usernamePrefix)+len(code)+1+2*usernameRandomBytes, 20)
	}
	_, err := streamCode("unknown")
	require.Error(t, err)
}

func TestRandomGeneratorsReturnUsableValues(t *testing.T) {
	suffix, err := randomHex(usernameRandomBytes)
	require.NoError(t, err)
	assert.Len(t, suffix, 2*usernameRandomBytes)

	secret, err := randomSecret()
	require.NoError(t, err)
	assert.NotEmpty(t, secret)

	other, err := randomSecret()
	require.NoError(t, err)
	assert.NotEqual(t, secret, other)
}
