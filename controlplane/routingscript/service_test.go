// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

func TestNewServiceRequiresDependencies(t *testing.T) {
	_, err := NewService(Options{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sandbox engine")
}

// A listener of another workspace is a 404, and the lookup is scoped to the resolved tenant.
func TestGetIsScopedToTheTenant(t *testing.T) {
	tnt := testTenant()
	listener := testListener(mailfacts.ListenerSubmission)
	store := &fakeStore{listener: listener}
	svc := &Service{store: store}

	_, err := svc.Get(context.Background(), tnt, listener.ID)
	require.NoError(t, err)
	require.NotNil(t, store.listenerParams)
	assert.Equal(t, tnt.ID, store.listenerParams.TenantID)
	assert.Equal(t, listener.ID, store.listenerParams.ID)
}

func TestGetMissingListenerIsNotFound(t *testing.T) {
	store := &fakeStore{listenerErr: errNoRows}
	svc := &Service{store: store}

	_, err := svc.Get(context.Background(), testTenant(), uuid.New())
	require.ErrorIs(t, err, ErrListenerNotFound)
}

func TestGetReturnsThePublishedRevision(t *testing.T) {
	listener := testListener(mailfacts.ListenerSubmission)
	revision := storedRevision(t, listener, 2, statusPublished, "function handle(mail, corbie) end", []byte{1}, policy.Dependencies{})
	listener.ActiveScriptRevisionID = &revision.ID
	store := &fakeStore{listener: listener, active: revision}
	svc := &Service{store: store}

	script, err := svc.Get(context.Background(), testTenant(), listener.ID)
	require.NoError(t, err)
	require.NotNil(t, script.Published)
	assert.EqualValues(t, 2, script.Published.Revision)
}

func TestRevisionMissingIsNotFound(t *testing.T) {
	store := &fakeStore{listener: testListener(mailfacts.ListenerMTA), revisionErr: errNoRows}
	svc := &Service{store: store}

	_, err := svc.Revision(context.Background(), testTenant(), store.listener.ID, 7)
	require.ErrorIs(t, err, ErrRevisionNotFound)
}

func TestExportWithoutPublishedRevisionIsNotFound(t *testing.T) {
	store := &fakeStore{listener: testListener(mailfacts.ListenerSubmission), activeErr: errNoRows}
	svc := &Service{store: store}

	_, err := svc.Export(context.Background(), testTenant(), store.listener.ID)
	require.ErrorIs(t, err, ErrNotPublished)
}

func TestExportRendersTheResolvedManifest(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	revision := storedRevision(t, listener, 4, statusPublished, "source", []byte{1}, policy.Dependencies{
		Names: map[policy.DepKind][]string{policy.DepRelay: {"hub"}},
	})
	store := &fakeStore{listener: listener, active: revision}
	svc := &Service{store: store}

	export, err := svc.Export(context.Background(), testTenant(), listener.ID)
	require.NoError(t, err)
	assert.EqualValues(t, 4, export.Revision)
	assert.Equal(t, "source", export.Source)
	assert.Equal(t, []string{"hub"}, export.Dependencies.Names[policy.DepRelay])
}

func bodyAccessService(q *fakeQueries) *Service {
	return &Service{store: &fakeStore{}, tx: &routingScriptTx{q: q}}
}

func TestBodyAccessIsMTAOnly(t *testing.T) {
	listener := testListener(mailfacts.ListenerSubmission)
	q := &fakeQueries{reloaded: listener}
	svc := bodyAccessService(q)

	_, err := svc.SetBodyAccess(context.Background(), testTenant(), listener.ID, true)
	require.ErrorIs(t, err, ErrBodyAccessNotMTA)
	assert.Equal(t, 1, q.lockCalls)
	assert.Nil(t, q.bodyAccess, "a refused change must not write")
}

func TestBodyAccessUpdatesAnMTAListener(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	updated := listener
	updated.ScriptBodyAccess = true
	q := &fakeQueries{reloaded: listener, bodyAccessRow: updated}
	svc := bodyAccessService(q)

	script, err := svc.SetBodyAccess(context.Background(), testTenant(), listener.ID, true)
	require.NoError(t, err)
	require.NotNil(t, q.bodyAccess)
	assert.True(t, q.bodyAccess.ScriptBodyAccess)
	assert.True(t, script.Listener.ScriptBodyAccess)
	assert.Equal(t, 1, q.lockCalls)
	assert.Equal(t, []string{"lock", "body_access"}, q.transactionLog)
}

func TestBodyAccessRefusesDisablingWhileTheLiveScriptUsesBody(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	listener.ScriptBodyAccess = true
	revision := storedRevision(t, listener, 2, statusPublished, "function handle(mail, corbie) local t = mail.body:text(8) end", []byte{1}, policy.Dependencies{})
	listener.ActiveScriptRevisionID = &revision.ID
	q := &fakeQueries{reloaded: listener, active: revision}
	svc := bodyAccessService(q)

	_, err := svc.SetBodyAccess(context.Background(), testTenant(), listener.ID, false)
	require.ErrorIs(t, err, ErrBodyAccessInUse)
	assert.Equal(t, 1, q.lockCalls)
	assert.Equal(t, []string{"lock", "active"}, q.transactionLog, "the live revision is read under the listener lock")
	assert.Nil(t, q.bodyAccess, "a refused change must not write")
}

func TestBodyAccessCanBeDisabledWithoutABodyScript(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	listener.ScriptBodyAccess = true
	revision := storedRevision(t, listener, 2, statusPublished, "function handle(mail, corbie) end", []byte{1}, policy.Dependencies{})
	listener.ActiveScriptRevisionID = &revision.ID
	updated := listener
	updated.ScriptBodyAccess = false
	q := &fakeQueries{reloaded: listener, active: revision, bodyAccessRow: updated}
	svc := bodyAccessService(q)

	script, err := svc.SetBodyAccess(context.Background(), testTenant(), listener.ID, false)
	require.NoError(t, err)
	require.NotNil(t, q.bodyAccess)
	assert.False(t, q.bodyAccess.ScriptBodyAccess)
	assert.False(t, script.Listener.ScriptBodyAccess)
	assert.Equal(t, []string{"lock", "active", "body_access", "active"}, q.transactionLog)
}

func TestBodyAccessLockFailureDoesNotWrite(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	lockErr := errors.New("lock timed out")
	q := &fakeQueries{reloaded: listener, lockErr: lockErr}
	svc := bodyAccessService(q)

	_, err := svc.SetBodyAccess(context.Background(), testTenant(), listener.ID, true)
	require.ErrorIs(t, err, lockErr)
	assert.Contains(t, err.Error(), "lock listener")
	assert.Nil(t, q.bodyAccess)
}

func TestBodyAccessMissingListenerIsNotFound(t *testing.T) {
	q := &fakeQueries{lockErr: errNoRows}
	svc := bodyAccessService(q)

	_, err := svc.SetBodyAccess(context.Background(), testTenant(), uuid.New(), true)
	require.ErrorIs(t, err, ErrListenerNotFound)
	assert.Nil(t, q.bodyAccess)
	assert.Equal(t, 1, q.lockCalls)
}

func TestBodyAccessTransactionFailureDoesNotLockOrWrite(t *testing.T) {
	beginErr := errors.New("begin failed")
	q := &fakeQueries{}
	tx := &routingScriptTx{q: q, err: beginErr}
	svc := &Service{store: &fakeStore{}, tx: tx}

	_, err := svc.SetBodyAccess(context.Background(), testTenant(), uuid.New(), true)
	require.ErrorIs(t, err, beginErr)
	assert.Equal(t, 1, tx.calls)
	assert.Equal(t, 0, q.lockCalls)
	assert.Nil(t, q.bodyAccess)
}

func TestRevisionsRejectsAnUnknownListener(t *testing.T) {
	store := &fakeStore{listenerErr: errNoRows}
	svc := &Service{store: store}
	page, err := ParsePage(testTenant(), uuid.New(), api.DefaultPageSize, "")
	require.NoError(t, err)

	_, err = svc.Revisions(context.Background(), testTenant(), uuid.New(), page)
	require.ErrorIs(t, err, ErrListenerNotFound)
}

func TestRevisionsPassesTheCursorToTheQuery(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	store := &fakeStore{listener: listener, rows: []db.ListenerScript{}}
	svc := &Service{store: store}
	page, err := ParsePage(testTenant(), listener.ID, 10, "")
	require.NoError(t, err)
	page.Cursor = []string{"12"}

	_, err = svc.Revisions(context.Background(), testTenant(), listener.ID, page)
	require.NoError(t, err)
	require.NotNil(t, store.listParams)
	assert.True(t, store.listParams.HasCursor)
	assert.EqualValues(t, 12, store.listParams.BeforeRevision)
	assert.EqualValues(t, 11, store.listParams.Limit)
}

func TestBeforeRevisionRejectsAForeignCursor(t *testing.T) {
	_, err := beforeRevision(api.Page{Size: 10, Cursor: []string{"not-a-revision"}})
	require.ErrorIs(t, err, api.ErrInvalidPageToken)
}
