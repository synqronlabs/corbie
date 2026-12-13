// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

func TestGetMapsNoRowsToNotFound(t *testing.T) {
	f := newFixture(t)
	f.store.readErr = pgx.ErrNoRows

	_, err := f.svc.Get(context.Background(), f.tenant, uuid.New())
	require.ErrorIs(t, err, ErrNotFound)

	_, err = f.svc.GetByRef(context.Background(), f.tenant, "risk")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestDeleteRefusesAnEndpointAPublishedScriptNames(t *testing.T) {
	f := newFixture(t)
	f.store.references = 1

	err := f.svc.Delete(context.Background(), f.tenant, f.store.row.ID)
	require.ErrorIs(t, err, ErrReferenced)
	assert.Empty(t, f.store.deleted, "a referenced endpoint is not deleted")
	assert.Empty(t, f.store.enqueued, "its secrets are kept")
}

func TestDeleteQueuesTheSigningSecretAndTheCredential(t *testing.T) {
	f := newFixture(t)
	header, ref := "Authorization", credentialVersionPath(f.tenant.ID, f.store.row.ID, uuid.New())+"#v=1"
	f.store.row.CredentialHeader, f.store.row.CredentialVaultPath = &header, &ref

	require.NoError(t, f.svc.Delete(context.Background(), f.tenant, f.store.row.ID))
	require.Len(t, f.store.deleted, 1)

	queued := make([]string, len(f.store.enqueued))
	for i, job := range f.store.enqueued {
		queued[i] = job.VaultPath
	}
	assert.ElementsMatch(t, []string{ref, f.store.row.VaultPath}, queued,
		"both the credential and the signing secret are removed from OpenBao")
	for _, job := range f.store.enqueued {
		assert.Equal(t, fixtureNow, job.AvailableAt, "a deletion leaves nothing to wait for")
	}
}

func TestDeleteMapsTheReferenceTriggerToConflict(t *testing.T) {
	f := newFixture(t)
	f.store.deleteErr = referenceViolation()

	err := f.svc.Delete(context.Background(), f.tenant, f.store.row.ID)
	require.ErrorIs(t, err, ErrReferenced)
}

func TestSetActiveRefusesDeactivatingAReferencedEndpoint(t *testing.T) {
	f := newFixture(t)
	f.store.references = 1

	_, err := f.svc.SetActive(context.Background(), f.tenant, f.store.row.ID, false)
	require.ErrorIs(t, err, ErrReferenced)
	assert.False(t, f.store.active.IsActive)

	row, err := f.svc.SetActive(context.Background(), f.tenant, f.store.row.ID, true)
	require.NoError(t, err)
	assert.True(t, row.IsActive, "activating is never refused")
}

func TestSetActiveMapsTheReferenceTriggerToConflict(t *testing.T) {
	f := newFixture(t)
	f.store.writeErr = referenceViolation()

	_, err := f.svc.SetActive(context.Background(), f.tenant, f.store.row.ID, false)
	require.ErrorIs(t, err, ErrReferenced)
}

func TestListReadsOneRowMoreThanThePageNewestFirst(t *testing.T) {
	f := newFixture(t)
	page, err := ParsePage(f.tenant, 2, "")
	require.NoError(t, err)

	rows, err := f.svc.List(context.Background(), f.tenant, page)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, int32(3), f.store.listed.Limit, "a page reads one row beyond its size")
	assert.False(t, f.store.listed.HasCursor)
}

func TestPagesWalkBackwards(t *testing.T) {
	f := newFixture(t)
	second := f.store.row
	second.ID = uuid.New()
	second.CreatedAt = fixtureNow.Add(-time.Minute)
	all := []db.WebhookEndpoint{f.store.row, second}

	first, err := ParsePage(f.tenant, 1, "")
	require.NoError(t, err)
	_, tokens, err := api.Paginate(all, first, cursor)
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Next)

	forward, err := ParsePage(f.tenant, 1, tokens.Next)
	require.NoError(t, err)
	require.True(t, forward.HasCursor())
	_, tokens, err = api.Paginate(all[1:], forward, cursor)
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Previous, "a page after the first can go back")

	back, err := ParsePage(f.tenant, 1, tokens.Previous)
	require.NoError(t, err)
	require.True(t, back.Reverse)

	_, err = f.svc.List(context.Background(), f.tenant, back)
	require.NoError(t, err)
	assert.True(t, f.store.listedReverse.HasCursor)
	assert.Equal(t, all[1].ID, f.store.listedReverse.BeforeID, "the reverse page continues before its first row")
}

func TestListRejectsAMalformedCursor(t *testing.T) {
	f := newFixture(t)
	_, err := f.svc.List(context.Background(), f.tenant, api.Page{Size: 2, Cursor: []string{"not-a-time", uuid.New().String()}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}

func TestPageTokensAreBoundToTheWorkspace(t *testing.T) {
	f := newFixture(t)
	page, err := ParsePage(f.tenant, 1, "")
	require.NoError(t, err)
	_, tokens, err := api.Paginate([]db.WebhookEndpoint{f.store.row, f.store.row}, page, cursor)
	require.NoError(t, err)
	require.NotEmpty(t, tokens.Next)

	other := f.tenant
	other.ID = uuid.New()
	_, err = ParsePage(other, 1, tokens.Next)
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}

func TestNewServiceRequiresEveryDependency(t *testing.T) {
	_, err := NewService(Options{})
	require.Error(t, err)

	_, err = NewService(Options{Store: &fakeStore{}, Tx: fakeTx{}, Secrets: newFakeSecrets()})
	require.Error(t, err, "a logger is required")

	svc, err := NewService(Options{Store: &fakeStore{}, Tx: fakeTx{}, Secrets: newFakeSecrets(), Logger: discardLogger()})
	require.NoError(t, err)
	assert.NotNil(t, svc.resolver, "a nil resolver is the default resolver")
}
