package forwarding

import (
	"context"
	"testing"
	"time"
	"uuid"

	googleuuid "github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

func TestGetNotFoundMapsToAProblem(t *testing.T) {
	handler := newTestHandler(t, newFakeStore())
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: googleuuid.New()})

	res, err := handler.GetSMTPForwardDestination(ctx, gen.GetSMTPForwardDestinationParams{
		Slug: gen.TenantSlug("acme"), DestinationID: uuid.New(),
	})

	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "smtp_forward_destination_not_found", notFound.Response.Code)
}

func TestGetByRefNotFoundMapsToAProblem(t *testing.T) {
	handler := newTestHandler(t, newFakeStore())
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: googleuuid.New()})

	res, err := handler.GetSMTPForwardDestinationByRef(ctx, gen.GetSMTPForwardDestinationByRefParams{
		Slug: gen.TenantSlug("acme"), DestinationRef: "fwd_missing",
	})

	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "smtp_forward_destination_not_found", notFound.Response.Code)
}

func TestDeleteNotFoundMapsToAProblem(t *testing.T) {
	handler := newTestHandler(t, newFakeStore())
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: googleuuid.New()})

	res, err := handler.DeleteSMTPForwardDestination(ctx, gen.DeleteSMTPForwardDestinationParams{
		Slug: gen.TenantSlug("acme"), DestinationID: uuid.New(),
	})

	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "smtp_forward_destination_not_found", notFound.Response.Code)
}

func TestCreateDuplicateReferenceMapsToAConflict(t *testing.T) {
	store := newFakeStore()
	store.byRef, store.byRefErr = storedDestination(googleuuid.New()), nil
	handler := newTestHandler(t, store)
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: googleuuid.New(), Slug: "acme"})

	res, err := handler.CreateSMTPForwardDestination(ctx, &gen.CreateSMTPForwardDestinationRequest{
		DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "ops@partner.test",
	}, gen.CreateSMTPForwardDestinationParams{Slug: gen.TenantSlug("acme")})

	require.NoError(t, err)
	conflict, ok := res.(*gen.ConflictHeaders)
	require.True(t, ok)
	assert.Equal(t, "smtp_forward_destination_already_exists", conflict.Response.Code)
}

func TestCreateInvalidAddressMapsToValidation(t *testing.T) {
	handler := newTestHandler(t, newFakeStore())
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: googleuuid.New(), Slug: "acme"})

	res, err := handler.CreateSMTPForwardDestination(ctx, &gen.CreateSMTPForwardDestinationRequest{
		DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "not an address",
	}, gen.CreateSMTPForwardDestinationParams{Slug: gen.TenantSlug("acme")})

	require.NoError(t, err)
	unprocessable, ok := res.(*gen.UnprocessableContentHeaders)
	require.True(t, ok)
	assert.Equal(t, "validation_failed", unprocessable.Response.Code)
	require.Len(t, unprocessable.Response.Errors, 1)
	pointer, ok := unprocessable.Response.Errors[0].Pointer.Get()
	require.True(t, ok)
	assert.Equal(t, "/email_address", pointer)
}

func TestSendVerificationRateLimitCarriesRetryAfter(t *testing.T) {
	store := newFakeStore()
	store.lockedDest = storedDestination(googleuuid.New())
	store.lockedDestErr = nil
	store.recentCount = verificationLimit
	handler := newTestHandler(t, store)
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: store.lockedDest.TenantID, Slug: "acme"})

	res, err := handler.SendSMTPForwardDestinationVerification(ctx, gen.SendSMTPForwardDestinationVerificationParams{
		Slug: gen.TenantSlug("acme"), DestinationID: uuid.UUID(store.lockedDest.ID),
	})

	require.NoError(t, err)
	tooMany, ok := res.(*gen.TooManyRequestsHeaders)
	require.True(t, ok)
	assert.Equal(t, "smtp_forward_verification_rate_limited", tooMany.Response.Code)
	retryAfter, ok := tooMany.RetryAfter.Get()
	require.True(t, ok)
	assert.Equal(t, "3600", retryAfter)
}

func TestSendVerificationCooldownCarriesRetryAfter(t *testing.T) {
	store := newFakeStore()
	store.lockedDest = storedDestination(googleuuid.New())
	store.lockedDestErr = nil
	store.latest, store.latestErr = queuedJob(store.lockedDest.ID, testNow.Add(-30*time.Second)), nil
	handler := newTestHandler(t, store)
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: store.lockedDest.TenantID, Slug: "acme"})

	res, err := handler.SendSMTPForwardDestinationVerification(ctx, gen.SendSMTPForwardDestinationVerificationParams{
		Slug: gen.TenantSlug("acme"), DestinationID: uuid.UUID(store.lockedDest.ID),
	})

	require.NoError(t, err)
	tooMany, ok := res.(*gen.TooManyRequestsHeaders)
	require.True(t, ok)
	assert.Equal(t, "smtp_forward_verification_cooldown", tooMany.Response.Code)
	retryAfter, ok := tooMany.RetryAfter.Get()
	require.True(t, ok)
	assert.Equal(t, "60", retryAfter)
}

func TestConfirmReturnsNoStore(t *testing.T) {
	store := newFakeStore()
	store.tokenErr = nil
	store.token = tokenJob(googleuuid.New(), googleuuid.New())
	store.consumeErr = nil
	store.verifyEmailErr = nil
	handler := newTestHandler(t, store)

	res, err := handler.ConfirmSMTPForwardDestination(context.Background(), &gen.ConfirmSMTPForwardDestinationRequest{Token: "confirmation-token"})

	require.NoError(t, err)
	ok, isOK := res.(*gen.SMTPForwardDestinationConfirmationHeaders)
	require.True(t, isOK)
	assert.True(t, ok.Response.Verified)
	cacheControl, hasCacheControl := ok.CacheControl.Get()
	require.True(t, hasCacheControl)
	assert.Equal(t, "no-store", cacheControl)
}

func TestPlatformVerifyMapsAPendingDestinationToNotFound(t *testing.T) {
	store := newFakeStore()
	store.tenantRow, store.tenantErr = dbTenant(googleuuid.New()), nil
	handler := newTestHandler(t, store)
	ctx := identity.WithPrincipal(context.Background(), identity.Principal{Kind: identity.Human, UserID: googleuuid.New(), PlatformAdmin: true})

	res, err := handler.PlatformVerifySMTPForwardDestination(ctx, &gen.PlatformVerifySMTPForwardDestinationRequest{
		Reason: "owner asked support",
	}, gen.PlatformVerifySMTPForwardDestinationParams{Slug: gen.TenantSlug("acme"), DestinationID: uuid.New()})

	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "smtp_forward_destination_not_found", notFound.Response.Code)
}

func TestListReturnsMappedDestinations(t *testing.T) {
	tenantID, destinationID := googleuuid.New(), googleuuid.New()
	store := newFakeStore()
	store.listRows = []db.ListSMTPForwardDestinationsByTenantRow{{
		ID: destinationID, TenantID: tenantID, DestinationRef: "fwd_ops", DisplayName: "Operations",
		EmailAddress: "ops@partner.test", VerificationStatus: "verified", VerificationMethod: ptr("email"),
		VerifiedAt: pgtype.Timestamptz{Time: testNow, Valid: true}, CreatedAt: testNow, UpdatedAt: testNow,
		DeliveryStatus: "sent", SentAt: pgtype.Timestamptz{Time: testNow, Valid: true},
	}}
	handler := newTestHandler(t, store)
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: tenantID, Slug: "acme"})

	res, err := handler.ListSMTPForwardDestinations(ctx, gen.ListSMTPForwardDestinationsParams{
		Slug: gen.TenantSlug("acme"), PageSize: gen.NewOptInt(10),
	})

	require.NoError(t, err)
	ok, isOK := res.(*gen.ListSMTPForwardDestinationsOKHeaders)
	require.True(t, isOK)
	require.Len(t, ok.Response, 1)
	destination := ok.Response[0]
	assert.Equal(t, uuid.UUID(destinationID), destination.ID)
	assert.Equal(t, gen.SMTPForwardDestinationVerificationStatusVerified, destination.VerificationStatus)
	assert.Equal(t, gen.SMTPForwardVerificationDeliveryStatusSent, destination.DeliveryStatus)
	method, hasMethod := destination.VerificationMethod.Get()
	require.True(t, hasMethod)
	assert.Equal(t, gen.SMTPForwardDestinationVerificationMethodEmail, method)
	verifiedAt, hasVerifiedAt := destination.VerifiedAt.Get()
	require.True(t, hasVerifiedAt)
	assert.True(t, testNow.Equal(verifiedAt))
	sentAt, hasSentAt := destination.VerificationEmailSentAt.Get()
	require.True(t, hasSentAt)
	assert.True(t, testNow.Equal(sentAt))
}

func TestGetReturnsAPendingDestinationWithNoMethod(t *testing.T) {
	tenantID := googleuuid.New()
	store := newFakeStore()
	store.byTenant, store.byTenantErr = storedDestination(tenantID), nil
	handler := newTestHandler(t, store)
	ctx := tenant.WithTenant(context.Background(), tenant.Tenant{ID: tenantID, Slug: "acme"})

	res, err := handler.GetSMTPForwardDestination(ctx, gen.GetSMTPForwardDestinationParams{
		Slug: gen.TenantSlug("acme"), DestinationID: uuid.UUID(store.byTenant.ID),
	})

	require.NoError(t, err)
	ok, isOK := res.(*gen.SMTPForwardDestinationHeaders)
	require.True(t, isOK)
	assert.Equal(t, gen.SMTPForwardDestinationVerificationStatusPending, ok.Response.VerificationStatus)
	assert.True(t, ok.Response.VerificationMethod.IsNull(), "a pending destination has no verification method")
	assert.Equal(t, gen.SMTPForwardVerificationDeliveryStatusUnavailable, ok.Response.DeliveryStatus)
}
