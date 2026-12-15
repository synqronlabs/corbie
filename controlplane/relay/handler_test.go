// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"log/slog"
	"testing"
	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

// newTestHandler builds the handler over a mock querier, with the resource's real error table, so a
// test sees the problem a client would.
func newTestHandler(t *testing.T, q *dbmocks.MockQuerier) *Handler {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return NewHandler(newTestService(t, q, &fakeSecrets{}), errs)
}

// TestGetSMTPRelayByRefAnswers404WithTheRelaysCode checks that a reference the workspace does not
// have is the contract's 404 with the relay's own problem code, not the workspace's.
func TestGetSMTPRelayByRefAnswers404WithTheRelaysCode(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	q := newMockQuerier(t)
	q.EXPECT().GetSMTPRelayByRef(mock.Anything, db.GetSMTPRelayByRefParams{TenantID: workspace.ID, RelayRef: "missing"}).
		Return(db.SmtpRelay{}, pgx.ErrNoRows).Once()

	res, err := newTestHandler(t, q).GetSMTPRelayByRef(
		tenant.WithTenant(t.Context(), workspace), gen.GetSMTPRelayByRefParams{Slug: "acme", RelayRef: "missing"})

	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok, "a missing relay is 404")
	assert.Equal(t, "smtp_relay_not_found", notFound.Response.Code)
}

// TestGetSMTPRelayAnswers404ForAnotherWorkspacesRelay checks that a relay ID the workspace does not
// own is indistinguishable from one that does not exist.
func TestGetSMTPRelayAnswers404ForAnotherWorkspacesRelay(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	relayID := uuid.New()
	q := newMockQuerier(t)
	q.EXPECT().GetSMTPRelayByTenant(mock.Anything, db.GetSMTPRelayByTenantParams{ID: relayID, TenantID: workspace.ID}).
		Return(db.SmtpRelay{}, pgx.ErrNoRows).Once()

	res, err := newTestHandler(t, q).GetSMTPRelay(
		tenant.WithTenant(t.Context(), workspace), gen.GetSMTPRelayParams{Slug: "acme", RelayID: relayID})

	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "smtp_relay_not_found", notFound.Response.Code)
}

// TestCreateSMTPRelayReportsAValidationFailure checks the 422 a blank password produces, naming the
// field.
func TestCreateSMTPRelayReportsAValidationFailure(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}

	res, err := newTestHandler(t, newMockQuerier(t)).CreateSMTPRelay(
		tenant.WithTenant(t.Context(), workspace),
		&gen.CreateSMTPRelayRequest{
			RelayRef: "provider-primary", DisplayName: "Primary relay", Host: "smtp.provider.example",
			Port: 587, Username: "workspace-1", Password: " ",
		},
		gen.CreateSMTPRelayParams{Slug: "acme"})

	require.NoError(t, err)
	unprocessable, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok, "a blank password is 422")
	assert.Equal(t, "validation_failed", unprocessable.Response.Code)
	require.NotEmpty(t, unprocessable.Response.Errors)
	assert.Equal(t, gen.NewOptString("/password"), unprocessable.Response.Errors[0].Pointer)
}

// TestToAPIMasksThePassword is the API surface's promise: a relay's configuration is shown as
// written, and of its password only whether it is set and its length.
func TestToAPIMasksThePassword(t *testing.T) {
	active := true
	row := db.SmtpRelay{
		ID: uuid.New(), TenantID: uuid.New(), RelayRef: "provider-primary", DisplayName: "Primary relay",
		VaultPath: "tenants/t/resources/smtp-relays/r/versions/v", IsActive: &active, SecretPresent: true,
	}
	shown := toAPI(row)
	withConfig(&shown, row, Config{Host: " smtp.provider.example", Port: 587, Username: "workspace-1", PasswordLength: 13})

	assert.Equal(t, gen.SMTPRelay{
		ID: shown.ID, TenantID: shown.TenantID, RelayRef: "provider-primary", DisplayName: "Primary relay",
		IsActive: true, CredentialsPresent: true,
		Host: gen.NewOptString(" smtp.provider.example"), Port: gen.NewOptInt(587), Username: gen.NewOptString("workspace-1"),
		Password: gen.NewOptMaskedCredential(gen.MaskedCredential{Present: true, Length: 13}),
	}, shown)
}

// TestGetSMTPRelayAnswersWithoutAnUnreadableConfiguration checks that a relay whose configuration
// cannot be read now is still returned, without its configuration, rather than failing the read.
func TestGetSMTPRelayAnswersWithoutAnUnreadableConfiguration(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New()}
	row := relayRow(workspace.ID, uuid.New(), "relay#v=1")
	q := newMockQuerier(t)
	q.EXPECT().GetSMTPRelayByTenant(mock.Anything, db.GetSMTPRelayByTenantParams{ID: row.ID, TenantID: workspace.ID}).
		Return(row, nil).Once()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	handler := NewHandler(newTestService(t, q, &fakeSecrets{getErr: assert.AnError}), errs)

	res, err := handler.GetSMTPRelay(tenant.WithTenant(t.Context(), workspace), gen.GetSMTPRelayParams{Slug: "acme", RelayID: row.ID})

	require.NoError(t, err)
	found, ok := res.(*gen.GetSMTPRelayByRefOKHeaders)
	require.True(t, ok, "the relay is returned: %T", res)
	assert.Equal(t, row.ID, found.Response.ID)
	assert.False(t, found.Response.Host.Set, "the unreadable configuration is omitted")
	assert.False(t, found.Response.Password.Set)
}
