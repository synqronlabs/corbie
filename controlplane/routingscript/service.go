// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/quota"
	"corbie.sh/routing/luabox"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the routing-script operations read outside a transaction. *db.Queries
// implements it. Saves, activations, and body-access changes run through api.TxRunner instead,
// because they lock the listener and write atomically.
type Store interface {
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
	GetActiveListenerScriptByTenant(ctx context.Context, arg db.GetActiveListenerScriptByTenantParams) (db.ListenerScript, error)
	GetListenerScriptRevisionByTenant(ctx context.Context, arg db.GetListenerScriptRevisionByTenantParams) (db.ListenerScript, error)
	ListListenerScriptRevisionsByTenant(ctx context.Context, arg db.ListListenerScriptRevisionsByTenantParams) ([]db.ListenerScript, error)
}

// writeQueries are the generated queries a save, activation, or body-access change runs inside
// its transaction, where the listener row is locked.
type writeQueries interface {
	resolverQueries
	quota.Queries
	LockListenerForScriptMutation(ctx context.Context, arg db.LockListenerForScriptMutationParams) (db.Listener, error)
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
	GetListenerScriptRevisionByTenant(ctx context.Context, arg db.GetListenerScriptRevisionByTenantParams) (db.ListenerScript, error)
	GetActiveListenerScriptByTenant(ctx context.Context, arg db.GetActiveListenerScriptByTenantParams) (db.ListenerScript, error)
	NextListenerScriptRevision(ctx context.Context, listenerID uuid.UUID) (int32, error)
	CreateListenerScriptRevision(ctx context.Context, arg db.CreateListenerScriptRevisionParams) (db.ListenerScript, error)
	PruneListenerScriptRevisions(ctx context.Context, arg db.PruneListenerScriptRevisionsParams) (int64, error)
	SupersedePublishedListenerScript(ctx context.Context, listenerID uuid.UUID) error
	MarkListenerScriptPublished(ctx context.Context, arg db.MarkListenerScriptPublishedParams) (db.ListenerScript, error)
	SetListenerActiveScript(ctx context.Context, arg db.SetListenerActiveScriptParams) (db.Listener, error)
	SetListenerScriptBodyAccessByTenant(ctx context.Context, arg db.SetListenerScriptBodyAccessByTenantParams) (db.Listener, error)
	DeleteListenerScriptDependencies(ctx context.Context, listenerID uuid.UUID) error
	InsertListenerScriptDependency(ctx context.Context, arg db.InsertListenerScriptDependencyParams) error
}

// scriptReader is the read a script response makes inside a transaction.
type scriptReader interface {
	GetActiveListenerScriptByTenant(ctx context.Context, arg db.GetActiveListenerScriptByTenantParams) (db.ListenerScript, error)
}

// Options are what a Service is built from. All three are required: the engine compiles drafts
// and runs simulations, so the control plane fails startup without it rather than answering
// script operations with 503.
type Options struct {
	Store  Store
	Tx     api.TxRunner
	Engine *luabox.Engine
}

// Service holds the routing-script operations.
type Service struct {
	store  Store
	tx     api.TxRunner
	engine *luabox.Engine
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil || opts.Engine == nil {
		return nil, errors.New("routingscript: store, transactions, and the sandbox engine are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx, engine: opts.Engine}, nil
}

// Script is a listener's routing-script state: the listener and its live revision, if any.
type Script struct {
	Listener  db.Listener
	Published *db.ListenerScript
}

// Export is a published revision rendered for the caller: its source and resolved manifest.
type Export struct {
	ListenerID   uuid.UUID
	Revision     int32
	Source       string
	Dependencies policy.Dependencies
}

// Get returns the listener's published revision and body-access setting.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) (Script, error) {
	listener, err := s.get(ctx, t, listenerID)
	if err != nil {
		return Script{}, err
	}
	return scriptResponse(ctx, s.store, t.ID, listener)
}

// get loads the workspace's listener, so a listener of another workspace is a 404.
func (s *Service) get(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) (db.Listener, error) {
	row, err := s.store.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: listenerID, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Listener{}, ErrListenerNotFound
	}
	if err != nil {
		return db.Listener{}, fmt.Errorf("routingscript: read listener: %w", err)
	}
	return row, nil
}

// Revision returns one revision of the workspace's listener.
func (s *Service) Revision(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID, revision int32) (db.ListenerScript, error) {
	listener, err := s.get(ctx, t, listenerID)
	if err != nil {
		return db.ListenerScript{}, err
	}
	return revisionRow(ctx, s.store, t.ID, listener.ID, revision)
}

// revisionRow reads one revision, mapping an absent row to ErrRevisionNotFound.
func revisionRow(ctx context.Context, q revisionReader, tenantID, listenerID uuid.UUID, revision int32) (db.ListenerScript, error) {
	row, err := q.GetListenerScriptRevisionByTenant(ctx, db.GetListenerScriptRevisionByTenantParams{
		ListenerID: listenerID, TenantID: tenantID, Revision: revision,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ListenerScript{}, ErrRevisionNotFound
	}
	if err != nil {
		return db.ListenerScript{}, fmt.Errorf("routingscript: read revision: %w", err)
	}
	return row, nil
}

// revisionReader is the read one revision makes.
type revisionReader interface {
	GetListenerScriptRevisionByTenant(ctx context.Context, arg db.GetListenerScriptRevisionByTenantParams) (db.ListenerScript, error)
}

// Export renders the listener's published revision and its resolved manifest.
func (s *Service) Export(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) (Export, error) {
	listener, err := s.get(ctx, t, listenerID)
	if err != nil {
		return Export{}, err
	}
	row, err := s.store.GetActiveListenerScriptByTenant(ctx, db.GetActiveListenerScriptByTenantParams{ListenerID: listener.ID, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Export{}, ErrNotPublished
	}
	if err != nil {
		return Export{}, fmt.Errorf("routingscript: read published revision: %w", err)
	}
	dependencies, err := decodeDependencies(row.Dependencies)
	if err != nil {
		return Export{}, err
	}
	return Export{ListenerID: listener.ID, Revision: row.Revision, Source: row.Source, Dependencies: dependencies}, nil
}

// SetBodyAccess opts an MTA listener in or out of the mail.body methods. Submission listeners
// never spool a readable body, so the switch is refused for them. The listener stays locked from
// the live-script check through the write, serializing the switch with publication and rollback.
func (s *Service) SetBodyAccess(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID, enabled bool) (Script, error) {
	var script Script
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		script, err = setBodyAccessInTx(ctx, q, t, listenerID, enabled)
		return err
	})
	if err != nil {
		return Script{}, fmt.Errorf("routingscript: set body access: %w", err)
	}
	return script, nil
}

// setBodyAccessInTx changes body access under the same listener lock publication uses, so a
// concurrent publish cannot make a body-reading revision live while access is being disabled.
func setBodyAccessInTx(ctx context.Context, q writeQueries, t tenant.Tenant, listenerID uuid.UUID, enabled bool) (Script, error) {
	listener, err := q.LockListenerForScriptMutation(ctx, db.LockListenerForScriptMutationParams{ID: listenerID, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Script{}, ErrListenerNotFound
	}
	if err != nil {
		return Script{}, fmt.Errorf("routingscript: lock listener: %w", err)
	}
	if listener.ListenerType != mailfacts.ListenerMTA {
		return Script{}, ErrBodyAccessNotMTA
	}
	if !enabled {
		if err := refuseBodyAccessInUse(ctx, q, t.ID, listener.ID); err != nil {
			return Script{}, err
		}
	}
	updated, err := q.SetListenerScriptBodyAccessByTenant(ctx, db.SetListenerScriptBodyAccessByTenantParams{
		ScriptBodyAccess: enabled, ID: listener.ID, TenantID: t.ID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Script{}, ErrListenerNotFound
	}
	if err != nil {
		return Script{}, fmt.Errorf("routingscript: update body access: %w", err)
	}
	return scriptResponse(ctx, q, t.ID, updated)
}

// refuseBodyAccessInUse rejects disabling body access while the live revision uses mail.body.
func refuseBodyAccessInUse(ctx context.Context, q writeQueries, tenantID, listenerID uuid.UUID) error {
	active, err := q.GetActiveListenerScriptByTenant(ctx, db.GetActiveListenerScriptByTenantParams{
		ListenerID: listenerID, TenantID: tenantID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("routingscript: read live revision: %w", err)
	}
	usesBody, err := policy.UsesBody(active.Source)
	if err != nil {
		return fmt.Errorf("routingscript: inspect live revision: %w", err)
	}
	if usesBody {
		return ErrBodyAccessInUse
	}
	return nil
}

// scriptResponse renders a listener's script state, reading the published revision only when the
// listener has an active pointer.
func scriptResponse(ctx context.Context, q scriptReader, tenantID uuid.UUID, listener db.Listener) (Script, error) {
	script := Script{Listener: listener}
	if listener.ActiveScriptRevisionID == nil {
		return script, nil
	}
	row, err := q.GetActiveListenerScriptByTenant(ctx, db.GetActiveListenerScriptByTenantParams{ListenerID: listener.ID, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return script, nil
	}
	if err != nil {
		return Script{}, fmt.Errorf("routingscript: read published revision: %w", err)
	}
	script.Published = &row
	return script, nil
}
