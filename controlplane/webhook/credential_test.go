// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"strings"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// withCredential gives the fixture's endpoint a stored credential at a previous version.
func withCredential(f *fixture) string {
	header := "Authorization"
	ref := credentialVersionPath(f.tenant.ID, f.store.row.ID, uuid.New()) + "#v=1"
	f.store.row.CredentialHeader, f.store.row.CredentialVaultPath = &header, &ref
	return ref
}

func TestSetCredentialStoresTheValueInOpenBaoOnly(t *testing.T) {
	f := newFixture(t)
	previous := withCredential(f)

	updated, err := f.svc.SetCredential(context.Background(), f.tenant, f.store.row.ID, CredentialInput{Value: "Bearer sk-123"})
	require.NoError(t, err)

	require.NotNil(t, updated.CredentialHeader)
	assert.Equal(t, "Authorization", *updated.CredentialHeader, "the header defaults to Authorization")
	require.NotNil(t, updated.CredentialVaultPath)
	storedRef := *updated.CredentialVaultPath
	assert.Contains(t, storedRef, "/credentials/")
	assert.Equal(t, "Bearer sk-123", f.secrets.credentials[storedRef], "the value lives in OpenBao")
	assert.Equal(t, previous, f.store.enqueued[len(f.store.enqueued)-1].VaultPath,
		"the replaced credential is queued for deletion")

	require.Len(t, f.store.enqueued, 2)
	assert.Equal(t, strings.Split(storedRef, "#v=")[0], f.store.enqueued[0].VaultPath,
		"the new version is staged until the endpoint names it")
	assert.Equal(t, fixtureNow.Add(stagedSecretCleanupDelay), f.store.enqueued[0].AvailableAt)
	assert.Equal(t, []string{strings.Split(storedRef, "#v=")[0]}, f.store.cancelled)
}

func TestSetCredentialRefusesUnsafeHeaders(t *testing.T) {
	for _, tc := range []struct{ header, value string }{
		{"Cookie", "a=b"},
		{"X-Corbie-Signature", "forged"},
		{"Authorization", "Bearer a\r\nX-Injected: 1"},
	} {
		f := newFixture(t)
		_, err := f.svc.SetCredential(context.Background(), f.tenant, f.store.row.ID,
			CredentialInput{Header: tc.header, Value: tc.value})
		require.ErrorIs(t, err, ErrInvalidCredential, tc.header)
		assert.Empty(t, f.secrets.credentials, "nothing is written for a refused credential")
		assert.Nil(t, f.store.credential.CredentialHeader)
	}
}

func TestDeleteCredentialClearsAndQueuesCleanup(t *testing.T) {
	f := newFixture(t)
	ref := withCredential(f)

	updated, err := f.svc.DeleteCredential(context.Background(), f.tenant, f.store.row.ID)
	require.NoError(t, err)
	assert.Nil(t, updated.CredentialHeader)
	assert.Nil(t, updated.CredentialVaultPath)

	require.Len(t, f.store.enqueued, 1)
	assert.Equal(t, ref, f.store.enqueued[0].VaultPath)
	assert.Equal(t, kindCredential, f.store.enqueued[0].ResourceKind)
}

func TestDeleteCredentialIsIdempotent(t *testing.T) {
	f := newFixture(t)

	updated, err := f.svc.DeleteCredential(context.Background(), f.tenant, f.store.row.ID)
	require.NoError(t, err)
	assert.Nil(t, updated.CredentialHeader)
	assert.Empty(t, f.store.enqueued, "an endpoint without a credential queues nothing")
}

func TestCredentialIsScopedToTheWorkspace(t *testing.T) {
	f := newFixture(t)
	f.store.readErr = pgx.ErrNoRows

	_, err := f.svc.SetCredential(context.Background(), f.tenant, uuid.New(), CredentialInput{Value: "Bearer sk-123"})
	require.ErrorIs(t, err, ErrNotFound)
	assert.Empty(t, f.secrets.credentials, "nothing is written for another workspace's endpoint")

	_, err = f.svc.DeleteCredential(context.Background(), f.tenant, uuid.New())
	require.ErrorIs(t, err, ErrNotFound)
}
