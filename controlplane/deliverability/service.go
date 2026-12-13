// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package deliverability is the control plane's deliverability resource: a workspace's measured
// sending reputation. Abuse findings and their policy are the hosted product's, and a hold is the
// only thing core knows about them (core/ARCHITECTURE.md, "Services").
package deliverability

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the reputation operation reads. *db.Queries implements it.
type Store interface {
	GetTenantReputationStateForTenant(ctx context.Context, id uuid.UUID) (db.GetTenantReputationStateForTenantRow, error)
}

// Options are what a Service is built from.
type Options struct {
	Store  Store
	Logger *slog.Logger
}

// Service holds the deliverability operations.
type Service struct {
	store Store
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil {
		return nil, errors.New("deliverability: store is required")
	}
	return &Service{store: opts.Store}, nil
}

// Reputation returns the workspace's measured reputation, defaulting to 100 with no history.
func (s *Service) Reputation(ctx context.Context, t tenant.Tenant) (db.GetTenantReputationStateForTenantRow, error) {
	row, err := s.store.GetTenantReputationStateForTenant(ctx, t.ID)
	if err != nil {
		return db.GetTenantReputationStateForTenantRow{}, fmt.Errorf("deliverability: read reputation: %w", err)
	}
	return row, nil
}

// Handler answers the deliverability operations. The composed server embeds it.
type Handler struct {
	svc  *Service
	errs *api.Errors
}

// NewHandler returns the Handler, answering failures with errs.
func NewHandler(svc *Service, errs *api.Errors) *Handler { return &Handler{svc: svc, errs: errs} }

// GetTenantReputation returns the workspace's measured reputation.
func (h *Handler) GetTenantReputation(ctx context.Context, _ gen.GetTenantReputationParams) (gen.GetTenantReputationRes, error) {
	t, err := tenant.Current(ctx)
	if err != nil {
		return api.Fail[gen.GetTenantReputationRes](ctx, h.errs, err), nil
	}
	row, err := h.svc.Reputation(ctx, t)
	if err != nil {
		return api.Fail[gen.GetTenantReputationRes](ctx, h.errs, err), nil
	}
	return &gen.TenantReputationHeaders{XTraceID: api.TraceID(ctx), Response: toAPI(row)}, nil
}

func toAPI(row db.GetTenantReputationStateForTenantRow) gen.TenantReputation {
	out := gen.TenantReputation{
		TenantID: row.TenantID, Score: row.Score,
		ConsecutiveNegativeCount: row.ConsecutiveNegativeCount,
		SuccessfulDeliveryCount:  row.SuccessfulDeliveryCount,
		SuccessesSinceNegative:   row.SuccessesSinceNegative,
		NegativeFeedbackCount:    row.NegativeFeedbackCount,
	}
	if row.LastPositiveAt.Valid {
		out.LastPositiveAt = gen.NewOptNilDateTime(row.LastPositiveAt.Time.UTC())
	}
	if row.LastNegativeAt.Valid {
		out.LastNegativeAt = gen.NewOptNilDateTime(row.LastNegativeAt.Time.UTC())
	}
	if row.UpdatedAt.Valid {
		out.UpdatedAt = gen.NewOptNilDateTime(row.UpdatedAt.Time.UTC())
	}
	return out
}
