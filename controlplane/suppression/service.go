package suppression

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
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

// Options are what a Service is built from.
type Options struct {
	Store Store
	Tx    api.TxRunner
}

// Service holds the suppression operations.
type Service struct {
	store Store
	tx    api.TxRunner
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("suppression: store and transactions are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx}, nil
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

// checkQuota refuses a manual suppression when the workspace is at its manual suppression limit. A
// negative limit is unlimited. The quota enforcer every resource will share is not ported yet, so
// the one query pair the rule needs lives here.
func checkQuota(ctx context.Context, q db.Querier, tenantID uuid.UUID) error {
	quotas, err := q.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("suppression: read quota: %w", err)
	}
	if quotas.MaxManualTenantSuppressions < 0 {
		return nil
	}
	usage, err := q.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("suppression: read quota usage: %w", err)
	}
	if usage.ManualTenantSuppressions >= int64(quotas.MaxManualTenantSuppressions) {
		return ErrQuotaExceeded
	}
	return nil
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
	return nil
}
