// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"fmt"
	"time"

	"uuid"

	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// maxAuditDiffBytes bounds the source diff recorded with an activation.
const maxAuditDiffBytes = 32 * 1024

// auditRecorder writes one audit event in the caller's transaction.
type auditRecorder func(context.Context, identity.AuditEvent) error

// activationAudit is one publish, rollback, or unpublish as the audit log records it.
type activationAudit struct {
	tenantID   uuid.UUID
	listenerID uuid.UUID
	action     string
	previous   db.ListenerScript
	target     db.ListenerScript
	actor      identity.Principal
}

// recordActivation writes the audit row for a pointer move, with the source diff against the
// revision that was live before.
func recordActivation(ctx context.Context, record auditRecorder, event activationAudit) error {
	diff, truncated := auditDiff(event.previous, event.target)
	actorID, actorKind := identity.AuditActor(event.actor)
	details := map[string]any{
		"listener_id":     event.listenerID.String(),
		"from_revision":   event.previous.Revision,
		"to_revision":     event.target.Revision,
		"source_sha256":   event.target.SourceSha256,
		"source_diff":     diff,
		"diff_truncated":  truncated,
		"principal_id":    actorID,
		"principal_kind":  actorKind,
		"published_at_ms": time.Now().UnixMilli(),
	}
	err := record(ctx, identity.AuditEvent{
		TenantID: &event.tenantID, ActorID: actorID, ActorKind: actorKind,
		Action: event.action, ResourceType: "routing_script", ResourceID: event.listenerID.String(),
		Status: "success", Details: details,
	})
	if err != nil {
		return fmt.Errorf("routingscript: record audit: %w", err)
	}
	return nil
}

// auditDiff renders the source change between two revisions, capped at maxAuditDiffBytes.
func auditDiff(previous, target db.ListenerScript) (string, bool) {
	diff := unifiedDiff(previous.Source, target.Source, revisionLabel(previous.Revision), revisionLabel(target.Revision))
	if len(diff) <= maxAuditDiffBytes {
		return diff, false
	}
	return diff[:maxAuditDiffBytes], true
}

// revisionLabel names a revision in a diff header. Revision 0 is the listener's state before any
// script was published.
func revisionLabel(revision int32) string {
	if revision == 0 {
		return "(none)"
	}
	return fmt.Sprintf("revision %d", revision)
}
