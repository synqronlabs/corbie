// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	"corbie.sh/routing/luabox"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

// Activation actions recorded in the audit log.
const (
	actionPublish   = "routing_script.publish"
	actionRollback  = "routing_script.rollback"
	actionUnpublish = "routing_script.unpublish"
)

// DependencyError carries the diagnostics that made a revision's dependencies invalid when it was
// activated. It matches ErrDependenciesInvalid.
type DependencyError struct {
	Diagnostics []policy.Diagnostic
}

// Error returns the first error diagnostic, or the generic dependency message.
func (e *DependencyError) Error() string {
	for _, diagnostic := range e.Diagnostics {
		if diagnostic.Severity == policy.SeverityError {
			return diagnostic.Message
		}
	}
	return ErrDependenciesInvalid.Error()
}

// Unwrap makes the error match ErrDependenciesInvalid.
func (e *DependencyError) Unwrap() error { return ErrDependenciesInvalid }

// Publish makes a publishable revision live.
func (s *Service) Publish(ctx context.Context, t tenant.Tenant, actor identity.Principal, listenerID uuid.UUID, revision int32) (Script, error) {
	return s.activate(ctx, t, actor, activationRequest{listenerID: listenerID, revision: revision, action: actionPublish})
}

// Rollback points the listener at a previously published revision.
func (s *Service) Rollback(ctx context.Context, t tenant.Tenant, actor identity.Principal, listenerID uuid.UUID, revision int32) (Script, error) {
	return s.activate(ctx, t, actor, activationRequest{listenerID: listenerID, revision: revision, action: actionRollback, rollback: true})
}

// activationRequest is one publish or rollback.
type activationRequest struct {
	listenerID uuid.UUID
	revision   int32
	action     string
	rollback   bool
}

// activate moves the listener's active pointer in one transaction. A resource that vanished
// between the dependency recheck and the mirror write is a conflict, not an internal error.
func (s *Service) activate(ctx context.Context, t tenant.Tenant, actor identity.Principal, req activationRequest) (Script, error) {
	listener, err := s.get(ctx, t, req.listenerID)
	if err != nil {
		return Script{}, err
	}
	publishedBy, _ := identity.AuditActor(actor)
	act := activation{
		engine: s.engine, tenantID: t.ID, listener: listener, revision: req.revision,
		action: req.action, rollback: req.rollback, publishedBy: publishedBy, actor: actor,
	}
	var script Script
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		script, err = activateInTx(ctx, q, recorder(q), act)
		return err
	})
	if err != nil {
		if isForeignKeyViolation(err) {
			return Script{}, ErrDependencyUnavailable
		}
		return Script{}, fmt.Errorf("routingscript: activate revision: %w", err)
	}
	return script, nil
}

// activation is one publish or rollback request.
type activation struct {
	engine      *luabox.Engine
	tenantID    uuid.UUID
	listener    db.Listener
	revision    int32
	action      string
	rollback    bool
	publishedBy string
	actor       identity.Principal
}

// activateInTx applies a revision under the listener's lock. A revision already live is returned
// unchanged, so repeating a publish is idempotent.
func activateInTx(ctx context.Context, q writeQueries, record auditRecorder, act activation) (Script, error) {
	locked, err := q.LockListenerForScriptMutation(ctx, db.LockListenerForScriptMutationParams{ID: act.listener.ID, TenantID: act.tenantID})
	if err != nil {
		return Script{}, fmt.Errorf("routingscript: lock listener: %w", err)
	}
	target, err := revisionRow(ctx, q, act.tenantID, locked.ID, act.revision)
	if err != nil {
		return Script{}, err
	}
	if !publishable(target) {
		return Script{}, ErrNotPublishable
	}
	if act.rollback && target.Status == statusDraft {
		return Script{}, ErrNotRollbackable
	}
	usesBody, err := policy.UsesBody(target.Source)
	if err != nil {
		return Script{}, fmt.Errorf("routingscript: inspect revision source: %w", err)
	}
	if usesBody && !locked.ScriptBodyAccess {
		return Script{}, ErrBodyAccessRequired
	}
	if target.Status != statusPublished {
		if err := activateRevision(ctx, q, record, act, locked, target); err != nil {
			return Script{}, err
		}
	}
	return reloadScript(ctx, q, act.tenantID, locked.ID)
}

// activateRevision replaces the dependency mirror and moves the pointer, auditing the source
// diff against the revision that was live before.
func activateRevision(ctx context.Context, q writeQueries, record auditRecorder, act activation, locked db.Listener, target db.ListenerScript) error {
	if err := recheckDependencies(ctx, q, act.engine, act.tenantID, locked, target); err != nil {
		return err
	}
	previous, err := q.GetActiveListenerScriptByTenant(ctx, db.GetActiveListenerScriptByTenantParams{ListenerID: locked.ID, TenantID: act.tenantID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("routingscript: read published revision: %w", err)
	}
	if err := q.SupersedePublishedListenerScript(ctx, locked.ID); err != nil {
		return fmt.Errorf("routingscript: supersede published revision: %w", err)
	}
	if _, err := q.MarkListenerScriptPublished(ctx, db.MarkListenerScriptPublishedParams{ID: target.ID, PublishedBy: &act.publishedBy}); err != nil {
		return fmt.Errorf("routingscript: mark revision published: %w", err)
	}
	params := db.SetListenerActiveScriptParams{
		ScriptID: &target.ID, ListenerID: locked.ID, TenantID: act.tenantID,
	}
	if _, err := q.SetListenerActiveScript(ctx, params); err != nil {
		return fmt.Errorf("routingscript: activate revision: %w", err)
	}
	if err := replaceDependencies(ctx, q, act.tenantID, locked.ID, target.Dependencies); err != nil {
		return err
	}
	event := activationAudit{
		tenantID: act.tenantID, listenerID: locked.ID, action: act.action,
		previous: previous, target: target, actor: act.actor,
	}
	return recordActivation(ctx, record, event)
}

// recheckDependencies re-resolves a revision's manifest against the current resources. A
// dependency that is no longer usable makes the revision unpublishable; one that now resolves to
// a different pool is a conflict, because a saved revision's manifest is immutable.
func recheckDependencies(ctx context.Context, q writeQueries, engine *luabox.Engine, tenantID uuid.UUID, listener db.Listener, target db.ListenerScript) error {
	report, err := policy.Validate(ctx, engine, target.Source, listener.ListenerType, scriptResolver{queries: q, tenantID: tenantID, listener: listener})
	if err != nil {
		return fmt.Errorf("routingscript: revalidate revision: %w", err)
	}
	if !report.Valid() {
		return &DependencyError{Diagnostics: report.Diagnostics}
	}
	stored, err := decodeDependencies(target.Dependencies)
	if err != nil {
		return err
	}
	for name, poolID := range report.Dependencies.PoolIDs {
		if stored.PoolIDs[name] != poolID {
			return ErrDependenciesChanged
		}
	}
	return nil
}

// replaceDependencies rewrites the listener's dependency mirror. Its trigger locks and validates
// every referenced resource, which is what stops one from being removed while a script uses it.
func replaceDependencies(ctx context.Context, q writeQueries, tenantID, listenerID uuid.UUID, raw []byte) error {
	dependencies, err := decodeDependencies(raw)
	if err != nil {
		return err
	}
	if err := q.DeleteListenerScriptDependencies(ctx, listenerID); err != nil {
		return fmt.Errorf("routingscript: clear dependencies: %w", err)
	}
	for _, kind := range policy.DepKinds {
		for _, name := range dependencies.Names[kind] {
			params := db.InsertListenerScriptDependencyParams{ListenerID: listenerID, TenantID: tenantID, Kind: string(kind), Ref: name}
			if err := q.InsertListenerScriptDependency(ctx, params); err != nil {
				return fmt.Errorf("routingscript: record dependency %s %q: %w", kind, name, err)
			}
		}
	}
	return nil
}

// Remove unpublishes the listener's routing script. The listener runs its type default again,
// and the revision history is kept, so a rollback restores the script. A listener without a
// published script is returned unchanged.
func (s *Service) Remove(ctx context.Context, t tenant.Tenant, actor identity.Principal, listenerID uuid.UUID) (Script, error) {
	listener, err := s.get(ctx, t, listenerID)
	if err != nil {
		return Script{}, err
	}
	var script Script
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		script, err = unpublishInTx(ctx, q, recorder(q), t.ID, listener, actor)
		return err
	})
	if err != nil {
		return Script{}, fmt.Errorf("routingscript: remove revision: %w", err)
	}
	return script, nil
}

// unpublishInTx clears the listener's pointer, supersedes the live revision, clears the
// dependency mirror so its resources can change again, and audits the removed source.
func unpublishInTx(ctx context.Context, q writeQueries, record auditRecorder, tenantID uuid.UUID, listener db.Listener, actor identity.Principal) (Script, error) {
	locked, err := q.LockListenerForScriptMutation(ctx, db.LockListenerForScriptMutationParams{ID: listener.ID, TenantID: tenantID})
	if err != nil {
		return Script{}, fmt.Errorf("routingscript: lock listener: %w", err)
	}
	previous, err := q.GetActiveListenerScriptByTenant(ctx, db.GetActiveListenerScriptByTenantParams{ListenerID: locked.ID, TenantID: tenantID})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		return Script{}, fmt.Errorf("routingscript: read published revision: %w", err)
	default:
		if err := clearActiveScript(ctx, q, tenantID, locked.ID); err != nil {
			return Script{}, err
		}
		event := activationAudit{
			tenantID: tenantID, listenerID: locked.ID, action: actionUnpublish,
			previous: previous, actor: actor,
		}
		if err := recordActivation(ctx, record, event); err != nil {
			return Script{}, err
		}
	}
	return reloadScript(ctx, q, tenantID, locked.ID)
}

// clearActiveScript unpublishes the live revision in the caller's transaction.
func clearActiveScript(ctx context.Context, q writeQueries, tenantID, listenerID uuid.UUID) error {
	if _, err := q.SetListenerActiveScript(ctx, db.SetListenerActiveScriptParams{ListenerID: listenerID, TenantID: tenantID}); err != nil {
		return fmt.Errorf("routingscript: clear active revision: %w", err)
	}
	if err := q.SupersedePublishedListenerScript(ctx, listenerID); err != nil {
		return fmt.Errorf("routingscript: supersede published revision: %w", err)
	}
	if err := q.DeleteListenerScriptDependencies(ctx, listenerID); err != nil {
		return fmt.Errorf("routingscript: clear dependencies: %w", err)
	}
	return nil
}

// reloadScript reads the listener back after a mutation and renders its new state.
func reloadScript(ctx context.Context, q writeQueries, tenantID, listenerID uuid.UUID) (Script, error) {
	refreshed, err := q.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID})
	if err != nil {
		return Script{}, fmt.Errorf("routingscript: reload listener: %w", err)
	}
	return scriptResponse(ctx, q, tenantID, refreshed)
}

// recorder returns the audit writer for the caller's transaction, so the state change and its
// audit row commit or fail together.
func recorder(q db.Querier) auditRecorder {
	return func(ctx context.Context, event identity.AuditEvent) error {
		return identity.RecordAudit(ctx, q, event)
	}
}

// isForeignKeyViolation reports whether err is a foreign key violation, which a dependency
// trigger raises when a referenced resource was removed or deactivated concurrently.
func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
