// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// Store is what the suppression operations read and write outside a transaction. *db.Queries
// implements it.
type Store interface {
	GetTenantSuppression(ctx context.Context, arg db.GetTenantSuppressionParams) (db.TenantSuppressionList, error)
	UpdateTenantSuppression(ctx context.Context, arg db.UpdateTenantSuppressionParams) (db.TenantSuppressionList, error)
	DeleteTenantSuppression(ctx context.Context, arg db.DeleteTenantSuppressionParams) (db.TenantSuppressionList, error)
	ListTenantSuppressions(ctx context.Context, arg db.ListTenantSuppressionsParams) ([]db.TenantSuppressionList, error)
	ListTenantSuppressionsReverse(ctx context.Context, arg db.ListTenantSuppressionsReverseParams) ([]db.TenantSuppressionList, error)
	ListFilteredTenantSuppressions(ctx context.Context, arg db.ListFilteredTenantSuppressionsParams) ([]db.TenantSuppressionList, error)
	ListFilteredTenantSuppressionsReverse(ctx context.Context, arg db.ListFilteredTenantSuppressionsReverseParams) ([]db.TenantSuppressionList, error)
	CreateGlobalSuppression(ctx context.Context, arg db.CreateGlobalSuppressionParams) (db.GlobalSuppressionList, error)
	GetGlobalSuppression(ctx context.Context, canonicalEmailAddress string) (db.GlobalSuppressionList, error)
	UpdateGlobalSuppression(ctx context.Context, arg db.UpdateGlobalSuppressionParams) (db.GlobalSuppressionList, error)
	DeleteGlobalSuppression(ctx context.Context, canonicalEmailAddress string) (db.GlobalSuppressionList, error)
	ListGlobalSuppressions(ctx context.Context, arg db.ListGlobalSuppressionsParams) ([]db.GlobalSuppressionList, error)
}

// Projector publishes suppressions to the bucket edge agents check before a retry. *ippool.Journal
// implements it. A failed projection is logged: Postgres stays authoritative and the journal's
// sweep repairs the bucket.
type Projector interface {
	PublishSuppression(ctx context.Context, tenantID *uuid.UUID, canonicalRecipient, reason string, feedbackCount uint64, at time.Time) error
	RemoveSuppression(ctx context.Context, tenantID *uuid.UUID, canonicalRecipient string) error
}

// Options are what a Service is built from. Projector and Logger are optional.
type Options struct {
	Store     Store
	Tx        api.TxRunner
	Projector Projector
	Logger    *slog.Logger
}

// Service holds the suppression operations.
type Service struct {
	store     Store
	tx        api.TxRunner
	projector Projector
	logger    *slog.Logger
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("suppression: store and transactions are required")
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	return &Service{store: opts.Store, tx: opts.Tx, projector: opts.Projector, logger: logger}, nil
}

// project writes a suppression to the edge agents' bucket after it commits.
func (s *Service) project(ctx context.Context, tenantID *uuid.UUID, canonical string, reason *string, feedbackCount int64) {
	if s.projector == nil {
		return
	}
	value := ""
	if reason != nil {
		value = *reason
	}
	count := uint64(feedbackCount) // #nosec G115 -- feedback_count is a non-negative DB count
	if err := s.projector.PublishSuppression(ctx, tenantID, canonical, value, count, time.Now().UTC()); err != nil {
		telemetry.LoggerWithTrace(s.logger, ctx).ErrorContext(ctx, "publish suppression failed", "tenant_id", tenantID, "err", err)
	}
}

// unproject removes a suppression from the edge agents' bucket after it is deleted.
func (s *Service) unproject(ctx context.Context, tenantID *uuid.UUID, canonical string) {
	if s.projector == nil {
		return
	}
	if err := s.projector.RemoveSuppression(ctx, tenantID, canonical); err != nil {
		telemetry.LoggerWithTrace(s.logger, ctx).ErrorContext(ctx, "remove suppression projection failed", "tenant_id", tenantID, "err", err)
	}
}

// CreateTenant records a manual suppression for the workspace. An address the workspace already
// suppresses, whether manually or through feedback, is ErrAlreadyExists; a workspace over its
// manual suppression quota is ErrQuotaExceeded.
func (s *Service) CreateTenant(ctx context.Context, t tenant.Tenant, emailAddress string, reason *string) (db.TenantSuppressionList, error) {
	parsed, err := normalizeAddress(emailAddress)
	if err != nil {
		return db.TenantSuppressionList{}, api.Invalid(err.Error())
	}
	reason, err = normalizeTenantReason(reason)
	if err != nil {
		return db.TenantSuppressionList{}, api.Invalid(err.Error())
	}
	params := db.CreateManualTenantSuppressionParams{
		TenantID:              t.ID,
		EmailAddress:          parsed.Address,
		CanonicalEmailAddress: parsed.Canonical,
		Reason:                reason,
	}
	var created db.TenantSuppressionList
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		created, err = createTenant(ctx, q, params)
		return err
	})
	if err != nil {
		return db.TenantSuppressionList{}, err
	}
	s.project(ctx, &created.TenantID, created.CanonicalEmailAddress, created.Reason, created.FeedbackCount)
	return created, nil
}

// createTenant holds the workspace so two creates cannot both pass the quota, then inserts the
// manual suppression. A suppression feedback already wrote is a conflict, not a takeover: feedback
// owns the row and its source.
func createTenant(ctx context.Context, q db.Querier, params db.CreateManualTenantSuppressionParams) (db.TenantSuppressionList, error) {
	if _, err := q.LockTenantForSuppressionCreate(ctx, params.TenantID); err != nil {
		return db.TenantSuppressionList{}, fmt.Errorf("suppression: lock workspace: %w", err)
	}
	_, err := q.GetTenantSuppression(ctx, db.GetTenantSuppressionParams{
		TenantID: params.TenantID, CanonicalEmailAddress: params.CanonicalEmailAddress,
	})
	switch {
	case err == nil:
		return db.TenantSuppressionList{}, ErrAlreadyExists
	case !errors.Is(err, pgx.ErrNoRows):
		return db.TenantSuppressionList{}, fmt.Errorf("suppression: check existing: %w", err)
	}
	if err := checkQuota(ctx, q, params.TenantID); err != nil {
		return db.TenantSuppressionList{}, err
	}
	created, err := q.CreateManualTenantSuppression(ctx, params)
	if err != nil {
		if api.IsUniqueViolation(err) {
			return db.TenantSuppressionList{}, ErrAlreadyExists
		}
		return db.TenantSuppressionList{}, fmt.Errorf("suppression: insert: %w", err)
	}
	return created, nil
}

// GetTenant returns the workspace's suppression for an address, in any provider-equivalent form.
func (s *Service) GetTenant(ctx context.Context, t tenant.Tenant, emailAddress string) (db.TenantSuppressionList, error) {
	parsed, err := normalizeExistingAddress(emailAddress)
	if err != nil {
		return db.TenantSuppressionList{}, err
	}
	row, err := s.store.GetTenantSuppression(ctx, db.GetTenantSuppressionParams{
		TenantID: t.ID, CanonicalEmailAddress: parsed.Canonical,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.TenantSuppressionList{}, ErrNotFound
	}
	if err != nil {
		return db.TenantSuppressionList{}, fmt.Errorf("suppression: read: %w", err)
	}
	return row, nil
}

// UpdateTenant replaces the reason of a manual suppression. A feedback-derived suppression is
// ErrSystemManaged.
func (s *Service) UpdateTenant(ctx context.Context, t tenant.Tenant, emailAddress string, reason *string) (db.TenantSuppressionList, error) {
	parsed, err := normalizeExistingAddress(emailAddress)
	if err != nil {
		return db.TenantSuppressionList{}, err
	}
	current, err := s.store.GetTenantSuppression(ctx, db.GetTenantSuppressionParams{
		TenantID: t.ID, CanonicalEmailAddress: parsed.Canonical,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.TenantSuppressionList{}, ErrNotFound
	}
	if err != nil {
		return db.TenantSuppressionList{}, fmt.Errorf("suppression: read: %w", err)
	}
	if current.Source != nil {
		return db.TenantSuppressionList{}, ErrSystemManaged
	}
	reason, err = normalizeTenantReason(reason)
	if err != nil {
		return db.TenantSuppressionList{}, api.Invalid(err.Error())
	}
	updated, err := s.store.UpdateTenantSuppression(ctx, db.UpdateTenantSuppressionParams{
		Reason: reason, TenantID: t.ID, CanonicalEmailAddress: parsed.Canonical,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.TenantSuppressionList{}, ErrSystemManagedChanged
	}
	if err != nil {
		return db.TenantSuppressionList{}, fmt.Errorf("suppression: update: %w", err)
	}
	s.project(ctx, &updated.TenantID, updated.CanonicalEmailAddress, updated.Reason, updated.FeedbackCount)
	return updated, nil
}

// DeleteTenant removes a manual suppression, restoring delivery to the address. A feedback-derived
// suppression is ErrSystemManaged.
func (s *Service) DeleteTenant(ctx context.Context, t tenant.Tenant, emailAddress string) error {
	parsed, err := normalizeExistingAddress(emailAddress)
	if err != nil {
		return err
	}
	current, err := s.store.GetTenantSuppression(ctx, db.GetTenantSuppressionParams{
		TenantID: t.ID, CanonicalEmailAddress: parsed.Canonical,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("suppression: read: %w", err)
	}
	if current.Source != nil {
		return ErrSystemManaged
	}
	_, err = s.store.DeleteTenantSuppression(ctx, db.DeleteTenantSuppressionParams{
		TenantID: t.ID, CanonicalEmailAddress: parsed.Canonical,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrSystemManagedChanged
	}
	if err != nil {
		return fmt.Errorf("suppression: delete: %w", err)
	}
	tenantID := t.ID
	s.unproject(ctx, &tenantID, parsed.Canonical)
	return nil
}
