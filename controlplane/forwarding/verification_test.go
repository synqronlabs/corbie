// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package forwarding

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
)

func TestSendVerificationIsUnavailableWithoutMail(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store, false)

	_, err := svc.SendVerification(context.Background(), tenant.Tenant{ID: uuid.New()}, uuid.New())

	require.ErrorIs(t, err, ErrVerificationUnavailable)
	assert.Zero(t, store.lockCalls, "nothing is read when no mail can be sent")
}

func TestSendVerificationRefusesAVerifiedDestination(t *testing.T) {
	store := newFakeStore()
	store.lockedDest = storedDestination(uuid.New())
	store.lockedDest.VerificationStatus = "verified"
	store.lockedDestErr = nil
	svc := newTestService(t, store, true)

	_, err := svc.SendVerification(context.Background(), tenant.Tenant{ID: store.lockedDest.TenantID}, store.lockedDest.ID)

	require.ErrorIs(t, err, ErrAlreadyVerified)
	assert.Nil(t, store.enqueueParams)
}

func TestSendVerificationHonoursTheCooldown(t *testing.T) {
	store := newFakeStore()
	store.lockedDest = storedDestination(uuid.New())
	store.lockedDestErr = nil
	store.latest, store.latestErr = queuedJob(store.lockedDest.ID, testNow.Add(-30*time.Second)), nil
	svc := newTestService(t, store, true)

	_, err := svc.SendVerification(context.Background(), tenant.Tenant{ID: store.lockedDest.TenantID}, store.lockedDest.ID)

	require.ErrorIs(t, err, ErrVerificationCooldown)
	assert.Nil(t, store.enqueueParams)
}

func TestSendVerificationEnforcesTheWorkspaceLimit(t *testing.T) {
	store := newFakeStore()
	store.lockedDest = storedDestination(uuid.New())
	store.lockedDestErr = nil
	store.recentCount = verificationLimit
	svc := newTestService(t, store, true)

	_, err := svc.SendVerification(context.Background(), tenant.Tenant{ID: store.lockedDest.TenantID}, store.lockedDest.ID)

	require.ErrorIs(t, err, ErrVerificationRateLimited)
	assert.Nil(t, store.enqueueParams)
}

func TestSendVerificationReplacesTheEarlierRequest(t *testing.T) {
	tenantID := uuid.New()
	store := newFakeStore()
	store.lockedDest = storedDestination(tenantID)
	store.lockedDestErr = nil
	store.byTenant, store.byTenantErr = store.lockedDest, nil
	store.latest, store.latestErr = queuedJob(store.lockedDest.ID, testNow.Add(-time.Hour)), nil
	svc := newTestService(t, store, true)

	destination, err := svc.SendVerification(context.Background(), tenant.Tenant{ID: tenantID, Slug: "acme"}, store.lockedDest.ID)

	require.NoError(t, err)
	assert.Equal(t, "queued", destination.DeliveryStatus)
	require.NotNil(t, store.cancelParams)
	assert.Equal(t, store.lockedDest.ID.String(), *store.cancelParams.ResourceID)
	require.NotNil(t, store.clearParams)
	assert.Equal(t, store.lockedDest.ID.String(), *store.clearParams.ResourceID)
	require.NotNil(t, store.enqueueParams)
	assert.Equal(t,
		"forwarding_destination_verification:"+store.lockedDest.ID.String()+":"+testNow.Format(time.RFC3339Nano),
		store.enqueueParams.DedupeKey, "a resend is a new intent, so its key carries its moment")
}

func TestConfirmIgnoresAnUnknownToken(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store, true)

	verified, err := svc.Confirm(context.Background(), "unknown-token")

	require.NoError(t, err)
	assert.False(t, verified)
	assert.Nil(t, store.consumeParams)
}

func TestConfirmIgnoresAnExpiredToken(t *testing.T) {
	tenantID, destinationID := uuid.New(), uuid.New()
	store := newFakeStore()
	store.token, store.tokenErr = tokenJob(tenantID, destinationID), nil
	store.token.TokenExpiresAt = pgtype.Timestamptz{Time: testNow.Add(-time.Minute), Valid: true}
	svc := newTestService(t, store, true)

	verified, err := svc.Confirm(context.Background(), "expired-token")

	require.NoError(t, err)
	assert.False(t, verified)
	assert.Nil(t, store.consumeParams)
}

func TestConfirmIgnoresAnotherKindsToken(t *testing.T) {
	store := newFakeStore()
	store.token, store.tokenErr = tokenJob(uuid.New(), uuid.New()), nil
	store.token.Kind = string("workspace_invite")
	svc := newTestService(t, store, true)

	verified, err := svc.Confirm(context.Background(), "invite-token")

	require.NoError(t, err)
	assert.False(t, verified)
	assert.Nil(t, store.consumeParams)
}

func TestConfirmSpendsTheTokenOnce(t *testing.T) {
	tenantID, destinationID := uuid.New(), uuid.New()
	store := newFakeStore()
	store.token, store.tokenErr = tokenJob(tenantID, destinationID), nil
	store.consumeErr = nil
	store.verifyEmail, store.verifyEmailErr = storedDestination(tenantID), nil
	svc := newTestService(t, store, true)

	verified, err := svc.Confirm(context.Background(), "  confirmation-token  ")

	require.NoError(t, err)
	assert.True(t, verified)
	require.NotNil(t, store.consumeParams)
	assert.Equal(t, identity.HashToken("confirmation-token"), store.consumeParams.TokenHash, "the token is trimmed before hashing")
	require.NotNil(t, store.verifyEmailParams)
	assert.Equal(t, destinationID, store.verifyEmailParams.ID)
	assert.Equal(t, tenantID, store.verifyEmailParams.TenantID)
}

func TestConfirmReportsFalseWhenTheTokenWasAlreadySpent(t *testing.T) {
	store := newFakeStore()
	store.token, store.tokenErr = tokenJob(uuid.New(), uuid.New()), nil
	store.consumeErr = pgx.ErrNoRows
	svc := newTestService(t, store, true)

	verified, err := svc.Confirm(context.Background(), "spent-token")

	require.NoError(t, err)
	assert.False(t, verified)
	assert.Nil(t, store.verifyEmailParams, "a spent token must not verify a destination")
}

func TestConfirmReportsFalseWhenTheDestinationIsGone(t *testing.T) {
	store := newFakeStore()
	store.token, store.tokenErr = tokenJob(uuid.New(), uuid.New()), nil
	store.consumeErr = nil
	store.verifyEmailErr = pgx.ErrNoRows
	svc := newTestService(t, store, true)

	verified, err := svc.Confirm(context.Background(), "stale-token")

	require.NoError(t, err)
	assert.False(t, verified)
}

func TestPlatformVerifyMarksTheDestinationVerified(t *testing.T) {
	tenantID, destinationID, adminID := uuid.New(), uuid.New(), uuid.New()
	store := newFakeStore()
	store.tenantRow, store.tenantErr = dbTenant(tenantID), nil
	store.verifyPlatform, store.verifyPlatformErr = storedDestination(tenantID), nil
	store.verifyPlatform.VerificationStatus = "verified"
	store.verifyPlatform.VerificationMethod = ptr("platform_override")
	store.verifyPlatform.VerifiedAt = pgtype.Timestamptz{Time: testNow, Valid: true}
	svc := newTestService(t, store, true)
	admin := identity.Principal{Kind: identity.Human, UserID: adminID, PlatformAdmin: true}

	destination, err := svc.PlatformVerify(context.Background(), admin, "acme", destinationID, "  owner asked support  ")

	require.NoError(t, err)
	assert.Equal(t, "verified", destination.VerificationStatus)
	assert.Equal(t, "superseded", destination.DeliveryStatus)
	require.NotNil(t, store.verifyPlatformParams)
	assert.Equal(t, destinationID, store.verifyPlatformParams.ID)
	assert.Equal(t, tenantID, store.verifyPlatformParams.TenantID)
	require.NotNil(t, store.verifyPlatformParams.PrincipalID)
	assert.Equal(t, adminID.String(), *store.verifyPlatformParams.PrincipalID)
	require.NotNil(t, store.verifyPlatformParams.Reason)
	assert.Equal(t, "owner asked support", *store.verifyPlatformParams.Reason)
	require.NotNil(t, store.cancelParams, "a queued reminder is cancelled")
	require.NotNil(t, store.auditParams)
	assert.Equal(t, "smtp_forward_destination.platform_verify", store.auditParams.Action)
	assert.Equal(t, adminID.String(), store.auditParams.ActorID)
}

func TestPlatformVerifyRefusesANonPendingDestination(t *testing.T) {
	store := newFakeStore()
	store.tenantRow, store.tenantErr = dbTenant(uuid.New()), nil
	store.verifyPlatformErr = pgx.ErrNoRows
	svc := newTestService(t, store, true)
	admin := identity.Principal{Kind: identity.Human, UserID: uuid.New(), PlatformAdmin: true}

	_, err := svc.PlatformVerify(context.Background(), admin, "acme", uuid.New(), "reason")

	require.ErrorIs(t, err, ErrPendingNotFound)
	assert.Nil(t, store.auditParams, "nothing is audited when nothing changed")
}

func TestPlatformVerifyReportsAnUnknownWorkspace(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store, true)
	admin := identity.Principal{Kind: identity.Human, UserID: uuid.New(), PlatformAdmin: true}

	_, err := svc.PlatformVerify(context.Background(), admin, "missing", uuid.New(), "reason")

	require.ErrorIs(t, err, tenant.ErrNotFound)
	assert.Nil(t, store.verifyPlatformParams)
}

func TestPlatformVerifyRequiresAPrincipal(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store, true)

	_, err := svc.PlatformVerify(context.Background(), identity.Principal{}, "acme", uuid.New(), "reason")

	require.ErrorIs(t, err, ErrPlatformAdminRequired)
	assert.Nil(t, store.verifyPlatformParams)
}

func TestPlatformVerifyRequiresAReason(t *testing.T) {
	store := newFakeStore()
	svc := newTestService(t, store, true)
	admin := identity.Principal{Kind: identity.Human, UserID: uuid.New(), PlatformAdmin: true}

	_, err := svc.PlatformVerify(context.Background(), admin, "acme", uuid.New(), "   ")

	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Nil(t, store.verifyPlatformParams)
}

func ptr(value string) *string { return &value }
