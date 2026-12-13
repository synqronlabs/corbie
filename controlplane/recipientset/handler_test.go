// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// newTestHandler builds a handler over svc with the resource's real error table, so an assertion on
// the response type checks the mapping and the contract together.
func newTestHandler(t *testing.T, svc *Service) *Handler {
	t.Helper()
	problems, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	return NewHandler(svc, problems)
}

func workspaceContext(workspace tenant.Tenant) context.Context {
	return tenant.WithTenant(context.Background(), workspace)
}

func TestGetRecipientSetAnswersNotFoundWithTheResourceCode(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	handler := newTestHandler(t, newTestService(t, &fakeStore{setErr: pgx.ErrNoRows}))

	res, err := handler.GetRecipientSet(workspaceContext(workspace), gen.GetRecipientSetParams{Slug: "acme", SetRef: "priority"})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "recipient_set_not_found", notFound.Response.Code)
}

func TestCreateRecipientSetAnswersConflict(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	svc := newTestService(t, &fakeStore{})
	svc.tx = fakeTx{err: ErrAlreadyExists}
	handler := newTestHandler(t, svc)

	res, err := handler.CreateRecipientSet(workspaceContext(workspace), &gen.CreateRecipientSetRequest{SetRef: "priority"}, gen.CreateRecipientSetParams{Slug: "acme"})
	require.NoError(t, err)
	conflict, ok := res.(*gen.ConflictHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "recipient_set_already_exists", conflict.Response.Code)
}

func TestAddRecipientSetMemberAnswersConflict(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	setID := uuid.New()
	q := &fakeWrite{
		set:      db.RecipientSet{ID: setID, SetRef: "priority"},
		existing: []string{"user@example.com"},
	}
	handler := newTestHandler(t, newWriteService(t, &fakeStore{}, q))

	res, err := handler.AddRecipientSetMember(workspaceContext(workspace),
		&gen.RecipientSetMemberRequest{EmailAddress: "user@example.com"},
		gen.AddRecipientSetMemberParams{Slug: "acme", SetRef: "priority"})
	require.NoError(t, err)
	conflict, ok := res.(*gen.ConflictHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "recipient_set_member_already_exists", conflict.Response.Code)
}

// TestListRecipientSetMembersAnswersAnInvertedRangeAsBadRequest carries mxRaven's
// TestParseRecipientMemberTimeRange; parsing an RFC 3339 timestamp is now the contract's job, so
// only the order between the two is this resource's rule.
func TestListRecipientSetMembersAnswersAnInvertedRangeAsBadRequest(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	handler := newTestHandler(t, newTestService(t, &fakeStore{}))
	from := time.Date(2026, 7, 2, 10, 0, 0, 0, time.UTC)

	res, err := handler.ListRecipientSetMembers(workspaceContext(workspace), gen.ListRecipientSetMembersParams{
		Slug: "acme", SetRef: "priority", AddedFrom: gen.NewOptDateTime(from), AddedTo: gen.NewOptDateTime(from.Add(-time.Hour)),
	})
	require.NoError(t, err)
	badRequest, ok := res.(*gen.BadRequestHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "invalid_request", badRequest.Response.Code)
}

func TestBatchAddRecipientSetMembersAnswersAnEmptyBatchAsValidationFailure(t *testing.T) {
	workspace := tenant.Tenant{ID: uuid.New(), Slug: "acme"}
	handler := newTestHandler(t, newWriteService(t, &fakeStore{}, &fakeWrite{}))

	res, err := handler.BatchAddRecipientSetMembers(workspaceContext(workspace),
		&gen.RecipientSetMembersBatchRequest{}, gen.BatchAddRecipientSetMembersParams{Slug: "acme", SetRef: "priority"})
	require.NoError(t, err)
	unprocessable, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok, "got %T", res)
	assert.Equal(t, "validation_failed", unprocessable.Response.Code)
}
