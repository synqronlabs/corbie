package scheduler

import (
	"context"
	"encoding/json"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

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

	var tenantID pgtype.UUID
	if record.TenantID != nil {
		tenantID = pgtype.UUID{Bytes: *record.TenantID, Valid: true}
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
