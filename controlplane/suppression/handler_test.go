// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

func pgTimestamp(t time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: t, Valid: true}
}

func TestToAPIMarksManualSuppressions(t *testing.T) {
	reason := "bounce"
	addedAt := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	row := db.TenantSuppressionList{
		TenantID:     uuid.New(),
		EmailAddress: "user@example.test",
		Reason:       &reason,
		AddedAt:      pgTimestamp(addedAt),
		UpdatedAt:    addedAt,
	}

	response := toTenantAPI(row)

	systemManaged, ok := response.SystemManaged.Get()
	require.True(t, ok)
	assert.False(t, systemManaged)
	_, sourceSet := response.Source.Get()
	assert.False(t, sourceSet)
	feedbackCount, ok := response.FeedbackCount.Get()
	require.True(t, ok)
	assert.Zero(t, feedbackCount)
	gotAddedAt, ok := response.AddedAt.Get()
	require.True(t, ok)
	assert.Equal(t, addedAt, gotAddedAt)
	_, lastFeedbackSet := response.LastFeedbackAt.Get()
	assert.False(t, lastFeedbackSet)
}

func TestToAPIMarksFeedbackSuppressions(t *testing.T) {
	source := "one_click_unsubscribe"
	addedAt := time.Date(2026, time.March, 1, 12, 0, 0, 0, time.UTC)
	lastFeedbackAt := time.Date(2026, time.March, 4, 9, 30, 0, 0, time.UTC)
	row := db.TenantSuppressionList{
		TenantID:       uuid.New(),
		EmailAddress:   "user@example.test",
		Source:         &source,
		FeedbackCount:  3,
		AddedAt:        pgTimestamp(addedAt),
		LastFeedbackAt: pgTimestamp(lastFeedbackAt),
		UpdatedAt:      lastFeedbackAt,
	}

	response := toTenantAPI(row)

	systemManaged, ok := response.SystemManaged.Get()
	require.True(t, ok)
	assert.True(t, systemManaged)
	gotSource, ok := response.Source.Get()
	require.True(t, ok)
	assert.Equal(t, source, gotSource)
	feedbackCount, ok := response.FeedbackCount.Get()
	require.True(t, ok)
	assert.EqualValues(t, 3, feedbackCount)
	gotLastFeedback, ok := response.LastFeedbackAt.Get()
	require.True(t, ok)
	assert.Equal(t, lastFeedbackAt, gotLastFeedback)
}

func TestToGlobalAPIReportsANullReason(t *testing.T) {
	response := toGlobalAPI(db.GlobalSuppressionList{EmailAddress: "user@example.test", CanonicalEmailAddress: "user@example.test"})
	assert.True(t, response.Reason.IsNull(), "a global suppression with no reason is reported as null")
}

func TestNewServiceRequiresStoreAndTransactions(t *testing.T) {
	_, err := NewService(Options{})
	require.Error(t, err)

	_, err = NewService(Options{Store: newFakeStore()})
	require.Error(t, err)
}

func TestGetTenantSuppressionNotFoundMapsToProblem(t *testing.T) {
	handler := newTestHandler(t, newFakeStore())
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.GetTenantSuppression(ctx, gen.GetTenantSuppressionParams{
		Slug: gen.TenantSlug("acme"), EmailAddress: "user@example.test",
	})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "suppression_not_found", notFound.Response.Code)
}

func TestGetTenantSuppressionInvalidAddressMapsToBadRequest(t *testing.T) {
	handler := newTestHandler(t, newFakeStore())
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.GetTenantSuppression(ctx, gen.GetTenantSuppressionParams{
		Slug: gen.TenantSlug("acme"), EmailAddress: "not an address",
	})
	require.NoError(t, err)
	badRequest, ok := res.(*gen.BadRequestHeaders)
	require.True(t, ok)
	assert.Equal(t, "invalid_request", badRequest.Response.Code)
}

func TestGetGlobalSuppressionNotFoundMapsToProblem(t *testing.T) {
	handler := newTestHandler(t, newFakeStore())

	res, err := handler.GetGlobalSuppression(context.Background(), gen.GetGlobalSuppressionParams{
		EmailAddress: "user@example.test",
	})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "global_suppression_not_found", notFound.Response.Code)
}

func TestUpdateTenantSuppressionPassesANullReason(t *testing.T) {
	reason := "bounce"
	row := db.TenantSuppressionList{EmailAddress: "user@example.test", Reason: &reason}
	store := newFakeStore()
	store.tenantErr, store.tenantRow = nil, row
	store.updateTenantRow = db.TenantSuppressionList{EmailAddress: "user@example.test"}
	handler := newTestHandler(t, store)
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.UpdateTenantSuppression(ctx, &gen.UpdateTenantSuppressionRequest{}, gen.UpdateTenantSuppressionParams{
		Slug: gen.TenantSlug("acme"), EmailAddress: "user@example.test",
	})
	require.NoError(t, err)
	require.NotNil(t, store.updateTenantParams)
	assert.Nil(t, store.updateTenantParams.Reason, "a null reason clears the value")

	ok, isOK := res.(*gen.GetTenantSuppressionOKHeaders)
	require.True(t, isOK)
	_, reasonSet := ok.Response.Reason.Get()
	assert.False(t, reasonSet)
}

func TestListTenantSuppressionsShortSearchMapsToBadRequest(t *testing.T) {
	handler := newTestHandler(t, newFakeStore())
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.ListTenantSuppressions(ctx, gen.ListTenantSuppressionsParams{
		Slug: gen.TenantSlug("acme"), Q: gen.NewOptString("ab"),
	})
	require.NoError(t, err)
	badRequest, ok := res.(*gen.BadRequestHeaders)
	require.True(t, ok)
	assert.Equal(t, "invalid_request", badRequest.Response.Code)
}

func TestCreateTenantSuppressionInvalidAddressMapsToUnprocessable(t *testing.T) {
	handler := newTestHandler(t, newFakeStore())
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.CreateTenantSuppression(ctx, &gen.CreateTenantSuppressionRequest{
		EmailAddress: "not an address",
	}, gen.CreateTenantSuppressionParams{Slug: gen.TenantSlug("acme")})
	require.NoError(t, err)
	unprocessable, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok)
	assert.Equal(t, "validation_failed", unprocessable.Response.Code)
}

func TestCreateTenantSuppressionSetsLocation(t *testing.T) {
	row := db.TenantSuppressionList{EmailAddress: "user+tag@example.test"}
	store := newFakeStore()
	store.createTenantRow = row
	handler := newTestHandler(t, store)
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: uuid.New()})

	res, err := handler.CreateTenantSuppression(ctx, &gen.CreateTenantSuppressionRequest{
		EmailAddress: "user+tag@example.test",
	}, gen.CreateTenantSuppressionParams{Slug: gen.TenantSlug("acme")})
	require.NoError(t, err)
	created, ok := res.(*gen.TenantSuppressionHeaders)
	require.True(t, ok)
	location, ok := created.Location.Get()
	require.True(t, ok)
	assert.Equal(t, "/v1/tenants/acme/suppressions/user+tag@example.test", location)
}
