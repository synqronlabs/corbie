// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	"corbie.sh/routing/luabox"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

// newEngine returns a sandbox, skipping the test when the guest artifact is not built.
func newEngine(t *testing.T) *luabox.Engine {
	t.Helper()
	engine, err := luabox.NewEngine(context.Background())
	if errors.Is(err, luabox.ErrGuestUnavailable) {
		t.Skip("SKIPPING routing script tests: guest artifact missing; run make luabox-wasm")
	}
	require.NoError(t, err)
	t.Cleanup(func() { _ = engine.Close(context.Background()) })
	return engine
}

func testTenant() tenant.Tenant {
	return tenant.Tenant{ID: uuid.New(), Slug: "acme"}
}

func testListener(listenerType string) db.Listener {
	return db.Listener{
		ID: uuid.New(), TenantID: uuid.New(), ListenerType: listenerType,
		StreamType: "transactional", DisplayName: "Primary",
	}
}

func pointer[T any](value T) *T { return &value }

// fakeStore answers the reads a routing-script operation makes outside a transaction.
type fakeStore struct {
	listener       db.Listener
	listenerErr    error
	listenerParams *db.GetListenerByTenantParams

	active    db.ListenerScript
	activeErr error

	revision    db.ListenerScript
	revisionErr error

	rows       []db.ListenerScript
	listParams *db.ListListenerScriptRevisionsByTenantParams
	listErr    error
}

func (f *fakeStore) GetListenerByTenant(_ context.Context, arg db.GetListenerByTenantParams) (db.Listener, error) {
	f.listenerParams = &arg
	return f.listener, f.listenerErr
}

func (f *fakeStore) GetActiveListenerScriptByTenant(context.Context, db.GetActiveListenerScriptByTenantParams) (db.ListenerScript, error) {
	return f.active, f.activeErr
}

func (f *fakeStore) GetListenerScriptRevisionByTenant(context.Context, db.GetListenerScriptRevisionByTenantParams) (db.ListenerScript, error) {
	return f.revision, f.revisionErr
}

func (f *fakeStore) ListListenerScriptRevisionsByTenant(_ context.Context, arg db.ListListenerScriptRevisionsByTenantParams) ([]db.ListenerScript, error) {
	f.listParams = &arg
	return f.rows, f.listErr
}

// fakeResolverQueries answers a dependency resolution's tenant-scoped lookups.
type fakeResolverQueries struct {
	lease    db.GetDedicatedIPLeaseByRefRow
	leaseErr error

	relay    db.SmtpRelay
	relayErr error

	storage    db.StorageIntegration
	storageErr error

	endpoint    db.WebhookEndpoint
	endpointErr error

	template    db.AutoReplyTemplate
	templateErr error

	forward    db.SmtpForwardDestination
	forwardErr error

	set    db.RecipientSet
	setErr error

	domain    db.Domain
	domainErr error
}

func (f *fakeResolverQueries) GetDedicatedIPLeaseByRef(context.Context, db.GetDedicatedIPLeaseByRefParams) (db.GetDedicatedIPLeaseByRefRow, error) {
	return f.lease, f.leaseErr
}

func (f *fakeResolverQueries) GetSMTPRelayByRef(context.Context, db.GetSMTPRelayByRefParams) (db.SmtpRelay, error) {
	return f.relay, f.relayErr
}

func (f *fakeResolverQueries) GetStorageIntegrationByRef(context.Context, db.GetStorageIntegrationByRefParams) (db.StorageIntegration, error) {
	return f.storage, f.storageErr
}

func (f *fakeResolverQueries) GetWebhookEndpointByRef(context.Context, db.GetWebhookEndpointByRefParams) (db.WebhookEndpoint, error) {
	return f.endpoint, f.endpointErr
}

func (f *fakeResolverQueries) GetAutoReplyTemplateByRef(context.Context, db.GetAutoReplyTemplateByRefParams) (db.AutoReplyTemplate, error) {
	return f.template, f.templateErr
}

func (f *fakeResolverQueries) GetSMTPForwardDestinationByRef(context.Context, db.GetSMTPForwardDestinationByRefParams) (db.SmtpForwardDestination, error) {
	return f.forward, f.forwardErr
}

func (f *fakeResolverQueries) GetRecipientSetByRef(context.Context, db.GetRecipientSetByRefParams) (db.RecipientSet, error) {
	return f.set, f.setErr
}

func (f *fakeResolverQueries) GetDomainByName(context.Context, db.GetDomainByNameParams) (db.Domain, error) {
	return f.domain, f.domainErr
}

// fakeQueries answers the writes a save or activation makes inside its transaction, and records
// the order of the mutation calls so a test can assert the publish sequence.
type fakeQueries struct {
	fakeResolverQueries

	quotas    db.GetEffectiveTenantQuotasRow
	quotasErr error

	lockCalls  int
	lockParams *db.LockListenerForScriptMutationParams
	lockErr    error

	revision    db.ListenerScript
	revisionErr error

	active    db.ListenerScript
	activeErr error
	// activeRows and activeErrs answer successive active-revision reads, so a test can return the
	// revision that was live before an activation and the revision that is live after it.
	activeRows []db.ListenerScript
	activeErrs []error
	activeCall int

	next    int32
	nextErr error

	created   *db.CreateListenerScriptRevisionParams
	createErr error

	pruned   *db.PruneListenerScriptRevisionsParams
	pruneErr error

	superseded   int
	supersedeErr error

	marked  *db.MarkListenerScriptPublishedParams
	markErr error

	activated   *db.SetListenerActiveScriptParams
	activateErr error

	bodyAccess     *db.SetListenerScriptBodyAccessByTenantParams
	bodyAccessErr  error
	bodyAccessRow  db.Listener
	clearedDeps    int
	clearErr       error
	inserted       []db.InsertListenerScriptDependencyParams
	insertErr      error
	reloaded       db.Listener
	reloadErr      error
	transactionLog []string

	order []string
}

func (f *fakeQueries) GetEffectiveTenantQuotas(context.Context, uuid.UUID) (db.GetEffectiveTenantQuotasRow, error) {
	return f.quotas, f.quotasErr
}

func (f *fakeQueries) GetTenantQuotaUsage(context.Context, uuid.UUID) (db.GetTenantQuotaUsageRow, error) {
	return db.GetTenantQuotaUsageRow{}, nil
}

func (f *fakeQueries) CountListenerCredentialsByListener(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeQueries) CountWebhookSubscriptionsByListener(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeQueries) CountRecipientSetMembers(context.Context, uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeQueries) CountIPAddressesByPool(context.Context, *uuid.UUID) (int64, error) {
	return 0, nil
}

func (f *fakeQueries) ListDedicatedIPLeasesByPool(context.Context, uuid.UUID) ([]db.DedicatedIpLease, error) {
	return nil, nil
}

func (f *fakeQueries) LockListenerForScriptMutation(_ context.Context, arg db.LockListenerForScriptMutationParams) (db.Listener, error) {
	f.lockCalls++
	f.lockParams = &arg
	f.transactionLog = append(f.transactionLog, "lock")
	return f.reloaded, f.lockErr
}

func (f *fakeQueries) GetListenerByTenant(context.Context, db.GetListenerByTenantParams) (db.Listener, error) {
	return f.reloaded, f.reloadErr
}

func (f *fakeQueries) GetListenerScriptRevisionByTenant(context.Context, db.GetListenerScriptRevisionByTenantParams) (db.ListenerScript, error) {
	return f.revision, f.revisionErr
}

func (f *fakeQueries) GetActiveListenerScriptByTenant(context.Context, db.GetActiveListenerScriptByTenantParams) (db.ListenerScript, error) {
	f.transactionLog = append(f.transactionLog, "active")
	if len(f.activeRows) == 0 {
		return f.active, f.activeErr
	}
	index := min(f.activeCall, len(f.activeRows)-1)
	f.activeCall++
	var err error
	if index < len(f.activeErrs) {
		err = f.activeErrs[index]
	}
	return f.activeRows[index], err
}

func (f *fakeQueries) NextListenerScriptRevision(context.Context, uuid.UUID) (int32, error) {
	return f.next, f.nextErr
}

func (f *fakeQueries) CreateListenerScriptRevision(_ context.Context, arg db.CreateListenerScriptRevisionParams) (db.ListenerScript, error) {
	f.created = &arg
	f.order = append(f.order, "create")
	return db.ListenerScript{}, f.createErr
}

func (f *fakeQueries) PruneListenerScriptRevisions(_ context.Context, arg db.PruneListenerScriptRevisionsParams) (int64, error) {
	f.pruned = &arg
	f.order = append(f.order, "prune")
	return 0, f.pruneErr
}

func (f *fakeQueries) SupersedePublishedListenerScript(context.Context, uuid.UUID) error {
	f.superseded++
	f.order = append(f.order, "supersede")
	return f.supersedeErr
}

func (f *fakeQueries) MarkListenerScriptPublished(_ context.Context, arg db.MarkListenerScriptPublishedParams) (db.ListenerScript, error) {
	f.marked = &arg
	f.order = append(f.order, "mark")
	return f.revision, f.markErr
}

func (f *fakeQueries) SetListenerActiveScript(_ context.Context, arg db.SetListenerActiveScriptParams) (db.Listener, error) {
	f.activated = &arg
	f.order = append(f.order, "activate")
	return f.reloaded, f.activateErr
}

func (f *fakeQueries) SetListenerScriptBodyAccessByTenant(_ context.Context, arg db.SetListenerScriptBodyAccessByTenantParams) (db.Listener, error) {
	f.bodyAccess = &arg
	f.transactionLog = append(f.transactionLog, "body_access")
	return f.bodyAccessRow, f.bodyAccessErr
}

func (f *fakeQueries) DeleteListenerScriptDependencies(context.Context, uuid.UUID) error {
	f.clearedDeps++
	f.order = append(f.order, "clear")
	return f.clearErr
}

func (f *fakeQueries) InsertListenerScriptDependency(_ context.Context, arg db.InsertListenerScriptDependencyParams) error {
	f.inserted = append(f.inserted, arg)
	f.order = append(f.order, "insert")
	return f.insertErr
}

// routingScriptTx runs a transaction against fakeQueries through an adapter that satisfies db.Querier.
type routingScriptTx struct {
	q     *fakeQueries
	err   error
	calls int
}

func (f *routingScriptTx) RunInTx(_ context.Context, fn func(db.Querier) error) error {
	f.calls++
	if f.err != nil {
		return f.err
	}
	return fn(routingScriptTxQueries{q: f.q})
}

// routingScriptTxQueries exposes the listener/script queries a body-access transaction reaches from
// fakeQueries; the embedded Querier makes it satisfy db.Querier, and any other call fails.
type routingScriptTxQueries struct {
	db.Querier
	q *fakeQueries
}

func (t routingScriptTxQueries) LockListenerForScriptMutation(ctx context.Context, arg db.LockListenerForScriptMutationParams) (db.Listener, error) {
	return t.q.LockListenerForScriptMutation(ctx, arg)
}

func (t routingScriptTxQueries) GetActiveListenerScriptByTenant(ctx context.Context, arg db.GetActiveListenerScriptByTenantParams) (db.ListenerScript, error) {
	return t.q.GetActiveListenerScriptByTenant(ctx, arg)
}

func (t routingScriptTxQueries) SetListenerScriptBodyAccessByTenant(ctx context.Context, arg db.SetListenerScriptBodyAccessByTenantParams) (db.Listener, error) {
	return t.q.SetListenerScriptBodyAccessByTenant(ctx, arg)
}

// auditLog collects the audit events a mutation writes.
type auditLog struct {
	events []identity.AuditEvent
	err    error
}

func (l *auditLog) recorder() auditRecorder {
	return func(_ context.Context, event identity.AuditEvent) error {
		l.events = append(l.events, event)
		return l.err
	}
}

// storedRevision builds a stored revision row with its manifest encoded.
func storedRevision(t *testing.T, listener db.Listener, revision int32, status, source string, bytecode []byte, dependencies policy.Dependencies) db.ListenerScript {
	t.Helper()
	raw, err := json.Marshal(dependencies)
	require.NoError(t, err)
	return db.ListenerScript{
		ID: uuid.New(), ListenerID: listener.ID, TenantID: listener.TenantID, Revision: revision,
		Status: status, Source: source, Bytecode: bytecode, SourceSha256: "sha", SchemaVersion: "corbie/mail/v1",
		Dependencies: raw, Validation: []byte(`[]`),
	}
}

// errNoRows is the read result of a row that does not exist.
var errNoRows = pgx.ErrNoRows

// mustUUID parses a UUID a test writes as a literal.
func mustUUID(t *testing.T, value string) uuid.UUID {
	t.Helper()
	parsed, err := uuid.Parse(value)
	require.NoError(t, err)
	return parsed
}

// pgTimestamp wraps a time as the optional timestamp a stored row carries.
func pgTimestamp(value time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: value, Valid: true}
}
