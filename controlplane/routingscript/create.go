// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	"corbie.sh/quota"
	"corbie.sh/routing/luabox"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

// Create saves, compiles, and validates a new draft. A draft is stored even when it has errors so
// an author never loses work; only a publishable draft can go live.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, actor identity.Principal, listenerID uuid.UUID, source string) (db.ListenerScript, error) {
	listener, err := s.get(ctx, t, listenerID)
	if err != nil {
		return db.ListenerScript{}, err
	}
	createdBy, _ := identity.AuditActor(actor)
	d := draft{engine: s.engine, tenantID: t.ID, listener: listener, source: source, createdBy: createdBy}
	var created db.ListenerScript
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		created, err = createInTx(ctx, q, d)
		return err
	})
	if err != nil {
		return db.ListenerScript{}, fmt.Errorf("routingscript: create revision: %w", err)
	}
	return created, nil
}

// draft is one save: the sandbox that compiles it, the workspace and listener it belongs to, and
// the source and author it records.
type draft struct {
	engine    *luabox.Engine
	tenantID  uuid.UUID
	listener  db.Listener
	source    string
	createdBy string
}

// createInTx numbers and stores a draft under the listener's lock, so concurrent saves cannot
// take the same revision number, then prunes the history beyond the workspace's retention cap.
func createInTx(ctx context.Context, q writeQueries, d draft) (db.ListenerScript, error) {
	enforcer, err := quota.New(q)
	if err != nil {
		return db.ListenerScript{}, fmt.Errorf("routingscript: build quota enforcer: %w", err)
	}
	if err := enforcer.CheckScriptRevisionCreate(ctx, d.tenantID, len(d.source)); err != nil {
		var exceeded *quota.Error
		if errors.As(err, &exceeded) {
			return db.ListenerScript{}, api.WithDetail(ErrSourceQuotaExceeded,
				"source is %d bytes; this workspace allows %d bytes", len(d.source), exceeded.Limit)
		}
		return db.ListenerScript{}, fmt.Errorf("routingscript: check source quota: %w", err)
	}
	keep, err := enforcer.ScriptRevisionRetention(ctx, d.tenantID)
	if err != nil {
		return db.ListenerScript{}, fmt.Errorf("routingscript: read revision retention: %w", err)
	}
	locked, err := q.LockListenerForScriptMutation(ctx, db.LockListenerForScriptMutationParams{ID: d.listener.ID, TenantID: d.tenantID})
	if err != nil {
		return db.ListenerScript{}, fmt.Errorf("routingscript: lock listener: %w", err)
	}
	report, err := policy.Validate(ctx, d.engine, d.source, locked.ListenerType, scriptResolver{queries: q, tenantID: d.tenantID, listener: locked})
	if err != nil {
		return db.ListenerScript{}, fmt.Errorf("routingscript: validate draft: %w", err)
	}
	next, err := q.NextListenerScriptRevision(ctx, locked.ID)
	if err != nil {
		return db.ListenerScript{}, fmt.Errorf("routingscript: number revision: %w", err)
	}
	dependencies, validation, err := encodeReport(report)
	if err != nil {
		return db.ListenerScript{}, err
	}
	created, err := q.CreateListenerScriptRevision(ctx, db.CreateListenerScriptRevisionParams{
		ListenerID: locked.ID, TenantID: d.tenantID, Revision: next, Source: d.source,
		Bytecode: report.Bytecode, SourceSha256: report.SourceSHA256, SchemaVersion: report.SchemaVersion,
		Dependencies: dependencies, Validation: validation, CreatedBy: d.createdBy,
	})
	if err != nil {
		return db.ListenerScript{}, fmt.Errorf("routingscript: insert revision: %w", err)
	}
	if keep > 0 {
		if _, err := q.PruneListenerScriptRevisions(ctx, db.PruneListenerScriptRevisionsParams{ListenerID: locked.ID, KeepCount: keep}); err != nil {
			return db.ListenerScript{}, fmt.Errorf("routingscript: prune revisions: %w", err)
		}
	}
	return created, nil
}
