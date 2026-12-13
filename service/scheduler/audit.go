// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"encoding/json"

	"uuid"

	db "corbie.sh/store/postgres/gen"
)

type auditRecord struct {
	TenantID     *uuid.UUID
	Action       string
	ResourceType string
	ResourceID   string
	Status       string
	Details      map[string]any
}

func recordSystemAudit(ctx context.Context, queries db.Querier, record auditRecord) error {
	details, err := json.Marshal(record.Details)
	if err != nil {
		return err
	}

	var tenantID *uuid.UUID
	if record.TenantID != nil {
		tenantID = record.TenantID
	}

	_, err = queries.CreateAuditLog(ctx, db.CreateAuditLogParams{
		TenantID:     tenantID,
		ActorID:      "scheduler",
		ActorKind:    "system",
		Action:       record.Action,
		ResourceType: record.ResourceType,
		ResourceID:   stringPtr(record.ResourceID),
		Status:       record.Status,
		Details:      details,
	})
	return err
}
