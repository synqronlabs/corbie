// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/identity"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

const activationPoolID = "0190b5b4-0000-7000-8000-000000000001"

const activationSource = `local deps = { relay = { "hub" }, pool = { "vip" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "hub", pool = "vip" }
end`

func activationActor() identity.Principal {
	return identity.Principal{Kind: identity.Human, UserID: uuid.MustParse("11111111-1111-4111-8111-111111111111")}
}

func activationQueries(t *testing.T, listener db.Listener, target db.ListenerScript, published db.ListenerScript) *fakeQueries {
	t.Helper()
	refreshed := listener
	refreshed.ActiveScriptRevisionID = &published.ID
	return &fakeQueries{
		reloaded:   refreshed,
		revision:   target,
		activeRows: []db.ListenerScript{{}, published},
		activeErrs: []error{pgx.ErrNoRows, nil},
		fakeResolverQueries: fakeResolverQueries{
			relay: db.SmtpRelay{RelayRef: "hub", IsActive: pointer(true)},
			lease: db.GetDedicatedIPLeaseByRefRow{Ref: "vip", StreamType: "transactional", PoolID: mustUUID(t, activationPoolID)},
		},
	}
}

// Publishing moves the pointer, mirrors the manifest, and audits the source diff.
func TestPublishActivatesAndMirrorsDependencies(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	manifest := policy.Dependencies{
		Names:   map[policy.DepKind][]string{policy.DepRelay: {"hub"}, policy.DepPool: {"vip"}},
		PoolIDs: map[string]string{"vip": activationPoolID},
	}
	target := storedRevision(t, listener, 2, statusDraft, activationSource, []byte{1}, manifest)
	published := target
	published.Status = statusPublished
	q := activationQueries(t, listener, target, published)
	events := &auditLog{}

	script, err := activateInTx(context.Background(), q, events.recorder(), activation{
		engine: engine, tenantID: listener.TenantID, listener: listener, revision: 2,
		action: actionPublish, publishedBy: activationActor().UserID.String(), actor: activationActor(),
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"supersede", "mark", "activate", "clear", "insert", "insert"}, q.order)
	require.NotNil(t, q.marked)
	assert.Equal(t, target.ID, q.marked.ID)
	require.NotNil(t, q.activated)
	assert.Equal(t, &target.ID, q.activated.ScriptID)
	require.Len(t, q.inserted, 2)
	assert.Equal(t, "relay:hub", q.inserted[0].Kind+":"+q.inserted[0].Ref)
	assert.Equal(t, "pool:vip", q.inserted[1].Kind+":"+q.inserted[1].Ref)
	require.NotNil(t, script.Published)
	assert.EqualValues(t, 2, script.Published.Revision)

	require.Len(t, events.events, 1)
	event := events.events[0]
	assert.Equal(t, actionPublish, event.Action)
	assert.Equal(t, "routing_script", event.ResourceType)
	assert.EqualValues(t, 0, event.Details["from_revision"])
	assert.EqualValues(t, 2, event.Details["to_revision"])
	assert.NotEmpty(t, event.Details["source_diff"])
	assert.Equal(t, activationActor().UserID.String(), event.Details["principal_id"])
	assert.Equal(t, identity.AuditHuman, event.Details["principal_kind"])
}

// A pool ref that now names a different pool is a conflict: a saved revision's manifest is
// immutable.
func TestPublishRefusesARepointedPool(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	manifest := policy.Dependencies{
		Names:   map[policy.DepKind][]string{policy.DepRelay: {"hub"}, policy.DepPool: {"vip"}},
		PoolIDs: map[string]string{"vip": "0190b5b4-0000-7000-8000-0000000000aa"},
	}
	target := storedRevision(t, listener, 2, statusDraft, activationSource, []byte{1}, manifest)
	q := activationQueries(t, listener, target, target)

	_, err := activateInTx(context.Background(), q, (&auditLog{}).recorder(), activation{
		engine: engine, tenantID: listener.TenantID, listener: listener, revision: 2,
		action: actionPublish, publishedBy: "user-1", actor: activationActor(),
	})
	require.ErrorIs(t, err, ErrDependenciesChanged)
	assert.Empty(t, q.order, "a refused publish must not change anything")
}

func TestPublishRefusesAnInvalidDependency(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	manifest := policy.Dependencies{
		Names:   map[policy.DepKind][]string{policy.DepRelay: {"hub"}, policy.DepPool: {"vip"}},
		PoolIDs: map[string]string{"vip": activationPoolID},
	}
	target := storedRevision(t, listener, 2, statusDraft, activationSource, []byte{1}, manifest)
	q := activationQueries(t, listener, target, target)
	q.relay = db.SmtpRelay{RelayRef: "hub", IsActive: pointer(false)}

	_, err := activateInTx(context.Background(), q, (&auditLog{}).recorder(), activation{
		engine: engine, tenantID: listener.TenantID, listener: listener, revision: 2,
		action: actionPublish, publishedBy: "user-1", actor: activationActor(),
	})
	require.ErrorIs(t, err, ErrDependenciesInvalid)
	assert.Contains(t, err.Error(), `relay "hub" is inactive`)
	assert.Empty(t, q.order)
}

func TestPublishRefusesAnOldRevisionWithOversizedLiteralTimeout(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	source := `local deps = { endpoint = { "hook" } }
function handle(mail, corbie)
  corbie.http{ ref = "hook", timeout_ms = 900 }
end`
	manifest := policy.Dependencies{Names: map[policy.DepKind][]string{policy.DepEndpoint: {"hook"}}}
	target := storedRevision(t, listener, 2, statusDraft, source, []byte{1}, manifest)
	q := activationQueries(t, listener, target, target)
	q.endpoint = db.WebhookEndpoint{WebhookRef: "hook", IsActive: true}

	_, err := activateInTx(context.Background(), q, (&auditLog{}).recorder(), activation{
		engine: engine, tenantID: listener.TenantID, listener: listener, revision: 2,
		action: actionPublish, publishedBy: "user-1", actor: activationActor(),
	})
	require.ErrorIs(t, err, ErrDependenciesInvalid)
	assert.Contains(t, err.Error(), "maximum is 800")
	assert.Empty(t, q.order)
}

func TestPublishRefusesBodyScriptWithoutBodyAccess(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	source := `function handle(mail, corbie)
  local text = mail.body:text(16)
end`
	report, err := policy.Validate(context.Background(), engine, source, listener.ListenerType, nil)
	require.NoError(t, err)
	require.True(t, report.Valid(), "diagnostics: %+v", report.Diagnostics)
	target := storedRevision(t, listener, 2, statusDraft, source, report.Bytecode, report.Dependencies)
	published := target
	published.Status = statusPublished
	q := activationQueries(t, listener, target, published)

	_, err = activateInTx(context.Background(), q, (&auditLog{}).recorder(), activation{
		engine: engine, tenantID: listener.TenantID, listener: listener, revision: 2,
		action: actionPublish, publishedBy: "user-1", actor: activationActor(),
	})
	require.ErrorIs(t, err, ErrBodyAccessRequired)
	assert.Empty(t, q.order, "a refused publish must not change anything")

	listener.ScriptBodyAccess = true
	q = activationQueries(t, listener, target, published)
	_, err = activateInTx(context.Background(), q, (&auditLog{}).recorder(), activation{
		engine: engine, tenantID: listener.TenantID, listener: listener, revision: 2,
		action: actionPublish, publishedBy: "user-1", actor: activationActor(),
	})
	require.NoError(t, err)
	assert.NotEmpty(t, q.order)
}

func TestPublishRefusesARevisionWithoutBytecode(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	target := storedRevision(t, listener, 2, statusDraft, "source", nil, policy.Dependencies{})
	q := &fakeQueries{reloaded: listener, revision: target}

	_, err := activateInTx(context.Background(), q, (&auditLog{}).recorder(), activation{
		engine: newEngine(t), tenantID: listener.TenantID, listener: listener, revision: 2,
		action: actionPublish, actor: activationActor(),
	})
	require.ErrorIs(t, err, ErrNotPublishable)
	assert.Empty(t, q.order)
}

func TestRollbackRefusesADraft(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	target := storedRevision(t, listener, 2, statusDraft, "source", []byte{1}, policy.Dependencies{})
	q := &fakeQueries{reloaded: listener, revision: target}

	_, err := activateInTx(context.Background(), q, (&auditLog{}).recorder(), activation{
		engine: newEngine(t), tenantID: listener.TenantID, listener: listener, revision: 2,
		action: actionRollback, rollback: true, actor: activationActor(),
	})
	require.ErrorIs(t, err, ErrNotRollbackable)
	assert.Empty(t, q.order)
}

// Rolling back to a superseded revision makes it live again and audits a rollback.
func TestRollbackReactivatesASupersededRevision(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	target := storedRevision(t, listener, 3, "superseded", activationSource, []byte{1}, policy.Dependencies{
		Names:   map[policy.DepKind][]string{policy.DepRelay: {"hub"}, policy.DepPool: {"vip"}},
		PoolIDs: map[string]string{"vip": activationPoolID},
	})
	published := target
	published.Status = statusPublished
	q := activationQueries(t, listener, target, published)
	events := &auditLog{}

	_, err := activateInTx(context.Background(), q, events.recorder(), activation{
		engine: engine, tenantID: listener.TenantID, listener: listener, revision: 3,
		action: actionRollback, rollback: true, publishedBy: "user-1", actor: activationActor(),
	})
	require.NoError(t, err)
	assert.Contains(t, q.order, "mark")
	require.Len(t, events.events, 1)
	assert.Equal(t, actionRollback, events.events[0].Action)
}

// Publishing the revision that is already live changes nothing.
func TestPublishIsIdempotentForTheLiveRevision(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	target := storedRevision(t, listener, 2, statusPublished, activationSource, []byte{1}, policy.Dependencies{})
	refreshed := listener
	refreshed.ActiveScriptRevisionID = &target.ID
	q := &fakeQueries{reloaded: refreshed, revision: target, activeRows: []db.ListenerScript{target}}

	script, err := activateInTx(context.Background(), q, (&auditLog{}).recorder(), activation{
		engine: newEngine(t), tenantID: listener.TenantID, listener: listener, revision: 2,
		action: actionPublish, actor: activationActor(),
	})
	require.NoError(t, err)
	assert.Empty(t, q.order)
	require.NotNil(t, script.Published)
}

// Removing a script clears the pointer and dependency mirror, supersedes the revision (kept, so a
// rollback restores it), and audits the removed source.
func TestRemoveUnpublishesAndKeepsHistory(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	previous := storedRevision(t, listener, 3, statusPublished, activationSource, []byte{1}, policy.Dependencies{})
	q := &fakeQueries{reloaded: listener, activeRows: []db.ListenerScript{previous}}
	events := &auditLog{}

	script, err := unpublishInTx(context.Background(), q, events.recorder(), listener.TenantID, listener, activationActor())
	require.NoError(t, err)
	assert.Equal(t, []string{"activate", "supersede", "clear"}, q.order)
	require.NotNil(t, q.activated)
	assert.Nil(t, q.activated.ScriptID, "the active pointer is cleared")
	assert.Nil(t, script.Published)

	require.Len(t, events.events, 1)
	event := events.events[0]
	assert.Equal(t, actionUnpublish, event.Action)
	assert.EqualValues(t, 3, event.Details["from_revision"])
	assert.EqualValues(t, 0, event.Details["to_revision"])
	assert.Contains(t, event.Details["source_diff"], "-function handle")
}

func TestRemoveIsIdempotent(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	q := &fakeQueries{reloaded: listener, activeRows: []db.ListenerScript{{}}, activeErrs: []error{pgx.ErrNoRows}}

	script, err := unpublishInTx(context.Background(), q, (&auditLog{}).recorder(), listener.TenantID, listener, activationActor())
	require.NoError(t, err)
	assert.Empty(t, q.order)
	assert.Nil(t, script.Published)
}

// Another workspace's listener is a 404 before any script state is touched.
func TestRemoveMissingListenerIsNotFound(t *testing.T) {
	svc := &Service{store: &fakeStore{listenerErr: errNoRows}}

	_, err := svc.Remove(context.Background(), testTenant(), activationActor(), uuid.New())
	require.ErrorIs(t, err, ErrListenerNotFound)
}

func TestForeignKeyViolationIsADependencyConflict(t *testing.T) {
	assert.True(t, isForeignKeyViolation(&pgconn.PgError{Code: "23503"}))
	assert.False(t, isForeignKeyViolation(&pgconn.PgError{Code: "23505"}))
}
