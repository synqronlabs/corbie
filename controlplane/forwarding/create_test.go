// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package forwarding

import (
	"context"
	"encoding/json"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/systemmail"
)

func TestCreateRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		in   CreateInput
	}{
		{"missing ref", CreateInput{DisplayName: "Operations", EmailAddress: "ops@partner.test"}},
		{"ref with a space", CreateInput{DestinationRef: "fwd ops", DisplayName: "Operations", EmailAddress: "ops@partner.test"}},
		{"missing display name", CreateInput{DestinationRef: "fwd_ops", EmailAddress: "ops@partner.test"}},
		{"invalid address", CreateInput{DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "not an address"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newFakeStore()
			svc := newTestService(t, store, true)
			_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New(), Slug: "acme"}, tc.in)
			var invalid *api.ValidationError
			require.ErrorAs(t, err, &invalid)
			assert.Zero(t, store.lockCalls, "validation happens before the transaction")
		})
	}
}

func TestCreateRejectsADuplicateReference(t *testing.T) {
	store := newFakeStore()
	store.byRef, store.byRefErr = storedDestination(uuid.New()), nil
	svc := newTestService(t, store, true)

	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New(), Slug: "acme"}, CreateInput{
		DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "ops@partner.test",
	})

	require.ErrorIs(t, err, ErrAlreadyExists)
	assert.Nil(t, store.createParams)
}

func TestCreateMapsTheAddressUniqueIndex(t *testing.T) {
	store := newFakeStore()
	store.createdErr = &pgconn.PgError{Code: "23505", ConstraintName: constraintAddressUnique}
	svc := newTestService(t, store, true)

	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New(), Slug: "acme"}, CreateInput{
		DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "ops@partner.test",
	})

	require.ErrorIs(t, err, ErrAddressExists)
}

func TestCreateQueuesTheVerificationMail(t *testing.T) {
	tenantID := uuid.New()
	store := newFakeStore()
	store.created = storedDestination(tenantID)
	store.byTenant, store.byTenantErr = store.created, nil
	store.latest, store.latestErr = queuedJob(store.created.ID, testNow), nil
	svc := newTestService(t, store, true)

	destination, err := svc.Create(context.Background(), tenant.Tenant{ID: tenantID, Slug: "acme"}, CreateInput{
		DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "ops@partner.test",
	})

	require.NoError(t, err)
	assert.Equal(t, "queued", destination.DeliveryStatus)
	require.NotNil(t, store.enqueueParams)
	assert.Equal(t, mailKind, store.enqueueParams.Kind)
	assert.Equal(t, "forwarding_destination_verification:"+store.created.ID.String(), store.enqueueParams.DedupeKey)
	assert.Equal(t, "ops@partner.test", store.enqueueParams.Recipient)
	assert.Equal(t, tenantID, *store.enqueueParams.TenantID)
	require.NotNil(t, store.enqueueParams.ResourceType)
	assert.Equal(t, resourceType, *store.enqueueParams.ResourceType)
	require.NotNil(t, store.enqueueParams.ResourceID)
	assert.Equal(t, store.created.ID.String(), *store.enqueueParams.ResourceID)
	var payload systemmail.ForwardingVerificationPayload
	require.NoError(t, json.Unmarshal(store.enqueueParams.Payload, &payload))
	assert.Equal(t, systemmail.ForwardingVerificationPayload{EmailAddress: "ops@partner.test", Reference: "fwd_ops"}, payload)
}

func TestCreateWithoutMailLeavesTheDestinationWaiting(t *testing.T) {
	tenantID := uuid.New()
	store := newFakeStore()
	store.created = storedDestination(tenantID)
	store.byTenant, store.byTenantErr = store.created, nil
	svc := newTestService(t, store, false)

	destination, err := svc.Create(context.Background(), tenant.Tenant{ID: tenantID, Slug: "acme"}, CreateInput{
		DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "ops@partner.test",
	})

	require.NoError(t, err)
	assert.Equal(t, "unavailable", destination.DeliveryStatus)
	assert.Nil(t, store.enqueueParams, "no verification is queued when mail cannot be sent")
}

func TestCreateRollsBackWhenTheWorkspaceIsGone(t *testing.T) {
	store := newFakeStore()
	store.lockedTenantErr = pgx.ErrNoRows
	svc := newTestService(t, store, true)

	_, err := svc.Create(context.Background(), tenant.Tenant{ID: uuid.New(), Slug: "acme"}, CreateInput{
		DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "ops@partner.test",
	})

	require.ErrorIs(t, err, tenant.ErrNotFound)
	assert.Nil(t, store.createParams)
}
