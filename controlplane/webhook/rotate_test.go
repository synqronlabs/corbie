// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRotateReplacesTheSecretAndQueuesTheOldOne(t *testing.T) {
	f := newFixture(t)
	oldPath, oldKid := f.store.row.VaultPath, f.store.row.SigningKid

	issued, err := f.svc.RotateSecret(context.Background(), f.tenant, f.store.row.ID)
	require.NoError(t, err)

	assert.True(t, strings.HasPrefix(issued.Secret, "whsec_"))
	assert.NotEqual(t, oldKid, issued.Endpoint.SigningKid, "the key ID is replaced with the secret")
	require.Len(t, f.secrets.signing, 1)
	assert.Equal(t, issued.Secret, f.secrets.signing[issued.Endpoint.VaultPath].SigningSecret)
	assert.NotEqual(t, oldPath, issued.Endpoint.VaultPath, "the new secret is a new version")
	assert.Empty(t, f.secrets.deleted, "the old version is removed by the cleanup sweep, not inline")

	require.Len(t, f.store.enqueued, 2)
	assert.Equal(t, strings.Split(issued.Endpoint.VaultPath, "#v=")[0], f.store.enqueued[0].VaultPath)
	assert.Equal(t, kindSigningSecret, f.store.enqueued[0].ResourceKind)
	assert.Equal(t, fixtureNow.Add(stagedSecretCleanupDelay), f.store.enqueued[0].AvailableAt,
		"the new version is staged until the endpoint names it")
	assert.Equal(t, oldPath, f.store.enqueued[1].VaultPath)
	assert.Equal(t, fixtureNow, f.store.enqueued[1].AvailableAt)
	assert.Equal(t, []string{strings.Split(issued.Endpoint.VaultPath, "#v=")[0]}, f.store.cancelled)
}

func TestRotateDiscardsTheNewSecretWhenTheUpdateFails(t *testing.T) {
	f := newFixture(t)
	f.store.writeErr = errors.New("database is unavailable")

	_, err := f.svc.RotateSecret(context.Background(), f.tenant, f.store.row.ID)
	require.Error(t, err)
	require.Len(t, f.secrets.deleted, 1, "the unused version is removed")
	assert.Contains(t, f.secrets.deleted[0], "/versions/")
}

func TestRotateMapsAMissingEndpointToNotFound(t *testing.T) {
	f := newFixture(t)
	f.store.readErr = pgx.ErrNoRows

	_, err := f.svc.RotateSecret(context.Background(), f.tenant, f.store.row.ID)
	require.ErrorIs(t, err, ErrNotFound)
	assert.Empty(t, f.secrets.signing, "nothing is written for a missing endpoint")
}
