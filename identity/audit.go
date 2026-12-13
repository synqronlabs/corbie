// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package identity

import (
	"context"
	"encoding/json"
	"fmt"
	"uuid"

	db "corbie.sh/store/postgres/gen"
)

// The audit actor kinds the audit_log table accepts.
const (
	AuditHuman   = "human"
	AuditMachine = "machine"
	AuditSystem  = "system"
)

// AuditEvent is one event written to the audit log. TenantID is nil for an
// event that belongs to no workspace, such as a sign-in.
type AuditEvent struct {
	TenantID     *uuid.UUID
	ActorID      string
	ActorKind    string
	Action       string
	ResourceType string
	ResourceID   string
	Status       string
	Details      map[string]any
}

// RecordAudit writes the event in the caller's transaction, so a state change
// and its audit row commit or fail together.
func RecordAudit(ctx context.Context, q db.Querier, event AuditEvent) error {
	details := []byte("{}")
	if event.Details != nil {
		encoded, err := json.Marshal(event.Details)
		if err != nil {
			return fmt.Errorf("identity: encode audit details: %w", err)
		}
		details = encoded
	}
	var tenantID *uuid.UUID
	if event.TenantID != nil {
		tenantID = event.TenantID
	}
	var resourceID *string
	if event.ResourceID != "" {
		resourceID = &event.ResourceID
	}
	if _, err := q.CreateAuditLog(ctx, db.CreateAuditLogParams{
		TenantID:     tenantID,
		ActorID:      event.ActorID,
		ActorKind:    event.ActorKind,
		Action:       event.Action,
		ResourceType: event.ResourceType,
		ResourceID:   resourceID,
		Status:       event.Status,
		Details:      details,
	}); err != nil {
		return fmt.Errorf("identity: record audit: %w", err)
	}
	return nil
}

// AuditActor names the principal and the actor kind an event records. A machine
// is its token, and an app is its installation.
func AuditActor(p Principal) (actorID, actorKind string) {
	switch p.Kind {
	case Human:
		return p.UserID.String(), AuditHuman
	case Machine:
		return p.TokenID.String(), AuditMachine
	case App:
		return p.InstallationID.String(), AuditMachine
	default:
		return "unknown", AuditSystem
	}
}
