// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

// fakeCredentialQuerier returns canned rows and records the prefix it was asked for.
type fakeCredentialQuerier struct {
	rows   []db.ListListenerCredentialNotificationCandidatesByUsernameRow
	err    error
	prefix string
}

func (q *fakeCredentialQuerier) ListListenerCredentialNotificationCandidatesByUsername(_ context.Context, prefix string) ([]db.ListListenerCredentialNotificationCandidatesByUsernameRow, error) {
	q.prefix = prefix
	if q.err != nil {
		return nil, q.err
	}
	return q.rows, nil
}

func TestDBStoreMapsCandidatesAndSkipsUnknownListenerTypes(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	querier := &fakeCredentialQuerier{rows: []db.ListListenerCredentialNotificationCandidatesByUsernameRow{
		{
			SecretHash:           "hash-1",
			TenantID:             tenantID,
			ListenerID:           listenerID,
			ListenerType:         ListenerTypeMTA,
			NotificationsEnabled: true,
		},
		{
			// A listener type this service does not authorize must be dropped
			// rather than defaulted into notification access.
			SecretHash:           "hash-2",
			TenantID:             tenantID,
			ListenerID:           uuid.New(),
			ListenerType:         "forwarding",
			NotificationsEnabled: true,
		},
	}}

	store, err := NewDBStore(querier)
	require.NoError(t, err)

	candidates, err := store.ListListenerCredentialsByUsername(context.Background(), "crb_key")
	require.NoError(t, err)
	assert.Equal(t, "crb_key", querier.prefix)
	require.Len(t, candidates, 1)
	assert.Equal(t, CredentialCandidate{
		SecretHash:           "hash-1",
		TenantID:             tenantID.String(),
		ListenerID:           listenerID.String(),
		ListenerType:         ListenerTypeMTA,
		NotificationsEnabled: true,
	}, candidates[0])
}

func TestDBStoreRequiresAQuerier(t *testing.T) {
	_, err := NewDBStore(nil)
	require.Error(t, err)
}

func TestDBStoreWrapsQueryFailure(t *testing.T) {
	store, err := NewDBStore(&fakeCredentialQuerier{err: errors.New("connection reset")})
	require.NoError(t, err)

	_, err = store.ListListenerCredentialsByUsername(context.Background(), "crb_key")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "connection reset")
}
