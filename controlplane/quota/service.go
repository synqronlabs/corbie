// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the quota operations read outside a transaction. *db.Queries implements it.
type Store interface {
	ListLimitProfiles(ctx context.Context, arg db.ListLimitProfilesParams) ([]db.ListLimitProfilesRow, error)
	GetLimitProfileByRef(ctx context.Context, profileRef string) (db.LimitProfile, error)
	GetLimitProfileWithLimitsByRef(ctx context.Context, profileRef string) (db.GetLimitProfileWithLimitsByRefRow, error)
	GetTenantBySlug(ctx context.Context, slug string) (db.Tenant, error)
	GetTenantLimitOverrides(ctx context.Context, tenantID uuid.UUID) (db.TenantLimitOverride, error)
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
	ListTenantFeatures(ctx context.Context, tenantID uuid.UUID) ([]db.TenantFeature, error)
}

// featureInboundSpamScan is the tenant feature that allows Rspamd scanning on a workspace's MTA
// listeners. The quota contract reports and sets it as mta_rspamd_scanning_enabled; a hosted
// product may also set it (core/docs/concepts/sending-and-receiving/inbound-mta.md).
const featureInboundSpamScan = "inbound_spam_scan"

// Options are what a Service is built from.
type Options struct {
	Store Store
	Tx    api.TxRunner
}

// Service holds the quota operations.
type Service struct {
	store Store
	tx    api.TxRunner
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("quota: store and transactions are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx}, nil
}

// View is the workspace's effective limits, its usage, and which limits it has passed.
type View struct {
	TenantID   uuid.UUID
	TenantSlug string
	Effective  db.GetEffectiveTenantQuotasRow
	Usage      db.GetTenantQuotaUsageRow
	OverLimit  map[string]bool
	// InboundSpamScan is the workspace's inbound_spam_scan feature; off without a row.
	InboundSpamScan bool
}

// Overrides is a workspace's own overrides of its profile's limits.
type Overrides struct {
	TenantID   uuid.UUID
	TenantSlug string
	Limits     limitPatch
	// InboundSpamScan is the workspace's inbound_spam_scan feature setting, nil when it has none.
	InboundSpamScan *bool
}

// profileInput is a profile creation.
type profileInput struct {
	ProfileRef  string
	DisplayName string
	Description *string
	IsActive    bool
	IsDefault   bool
	Limits      *limitPatch
}

// profileUpdate is a profile replacement.
type profileUpdate struct {
	DisplayName string
	Description *string
	IsActive    bool
	IsDefault   bool
	Limits      limitPatch
}

// Quotas returns the workspace's effective limits, usage, and over-limit map.
func (s *Service) Quotas(ctx context.Context, tenantID uuid.UUID, slug string) (View, error) {
	effective, err := s.store.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return View{}, fmt.Errorf("quota: read effective limits: %w", err)
	}
	usage, err := s.store.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return View{}, fmt.Errorf("quota: read usage: %w", err)
	}
	spamScan, err := s.inboundSpamScan(ctx, tenantID)
	if err != nil {
		return View{}, err
	}
	return View{
		TenantID: tenantID, TenantSlug: slug, Effective: effective, Usage: usage,
		OverLimit: overLimit(effective, usage), InboundSpamScan: spamScan != nil && *spamScan,
	}, nil
}

// inboundSpamScan reads the workspace's inbound_spam_scan setting, nil when it has none.
func (s *Service) inboundSpamScan(ctx context.Context, tenantID uuid.UUID) (*bool, error) {
	features, err := s.store.ListTenantFeatures(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("quota: read features: %w", err)
	}
	for _, feature := range features {
		if feature.Feature == featureInboundSpamScan {
			return &feature.Enabled, nil
		}
	}
	return nil, nil
}

// ListProfiles returns one page of profiles in reference order.
func (s *Service) ListProfiles(ctx context.Context, page api.Page) ([]db.ListLimitProfilesRow, error) {
	params := db.ListLimitProfilesParams{Limit: page.Limit()}
	if page.HasCursor() {
		params.HasCursor, params.AfterProfileRef = true, page.Cursor[0]
	}
	rows, err := s.store.ListLimitProfiles(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("quota: list profiles: %w", err)
	}
	return rows, nil
}

// CreateProfile creates a limit profile and its limits in one transaction.
func (s *Service) CreateProfile(ctx context.Context, in profileInput) (db.GetLimitProfileWithLimitsByRefRow, error) {
	profileRef, err := api.ResourceRef("profile_ref", in.ProfileRef)
	if err != nil {
		return db.GetLimitProfileWithLimitsByRefRow{}, err
	}
	displayName, err := api.DisplayName(in.DisplayName)
	if err != nil {
		return db.GetLimitProfileWithLimitsByRefRow{}, err
	}
	if in.IsDefault && !in.IsActive {
		return db.GetLimitProfileWithLimitsByRefRow{}, api.Invalid("default guardrail profile must be active")
	}
	values := defaultLimits()
	if in.Limits != nil {
		if err := validatePatch(*in.Limits); err != nil {
			return db.GetLimitProfileWithLimitsByRefRow{}, err
		}
		values = applyPatch(values, *in.Limits)
	}
	var row db.GetLimitProfileWithLimitsByRefRow
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		profile, err := q.CreateLimitProfile(ctx, db.CreateLimitProfileParams{
			ProfileRef: profileRef, DisplayName: displayName, Description: in.Description,
			IsActive: in.IsActive, IsDefault: in.IsDefault,
		})
		if err != nil {
			return err
		}
		if _, err := q.UpsertLimitProfileLimits(ctx, profileLimitParams(profile.ID, values)); err != nil {
			return err
		}
		row, err = q.GetLimitProfileWithLimitsByRef(ctx, profile.ProfileRef)
		return err
	})
	if err != nil {
		return db.GetLimitProfileWithLimitsByRefRow{}, createProfileError(err)
	}
	return row, nil
}

// GetProfile returns a profile by its reference.
func (s *Service) GetProfile(ctx context.Context, profileRef string) (db.GetLimitProfileWithLimitsByRefRow, error) {
	row, err := s.store.GetLimitProfileWithLimitsByRef(ctx, profileRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.GetLimitProfileWithLimitsByRefRow{}, ErrProfileNotFound
	}
	if err != nil {
		return db.GetLimitProfileWithLimitsByRefRow{}, fmt.Errorf("quota: read profile: %w", err)
	}
	return row, nil
}

// UpdateProfile replaces a profile's writable state. The active default cannot be deactivated or
// unset.
func (s *Service) UpdateProfile(ctx context.Context, profileRef string, in profileUpdate) (db.GetLimitProfileWithLimitsByRefRow, error) {
	displayName, err := api.DisplayName(in.DisplayName)
	if err != nil {
		return db.GetLimitProfileWithLimitsByRefRow{}, err
	}
	if in.IsDefault && !in.IsActive {
		return db.GetLimitProfileWithLimitsByRefRow{}, api.Invalid("default guardrail profile must be active")
	}
	if err := validatePatch(in.Limits); err != nil {
		return db.GetLimitProfileWithLimitsByRefRow{}, err
	}
	var row db.GetLimitProfileWithLimitsByRefRow
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := q.GetLimitProfileWithLimitsByRef(ctx, profileRef)
		if err != nil {
			return err
		}
		if current.IsDefault && (!in.IsDefault || !in.IsActive) {
			return ErrDefaultProfile
		}
		profile, err := q.UpdateLimitProfile(ctx, db.UpdateLimitProfileParams{
			ProfileRef: current.ProfileRef, DisplayName: displayName, Description: in.Description,
			IsActive: in.IsActive, IsDefault: in.IsDefault,
		})
		if err != nil {
			return err
		}
		values := applyPatch(limitsFromProfileRow(current), in.Limits)
		if _, err := q.UpsertLimitProfileLimits(ctx, profileLimitParams(profile.ID, values)); err != nil {
			return err
		}
		row, err = q.GetLimitProfileWithLimitsByRef(ctx, profile.ProfileRef)
		return err
	})
	if err != nil {
		return db.GetLimitProfileWithLimitsByRefRow{}, updateProfileError(err)
	}
	return row, nil
}

// DeleteProfile deletes a profile that is neither the default nor assigned to a workspace.
func (s *Service) DeleteProfile(ctx context.Context, profileRef string) error {
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := q.GetLimitProfileWithLimitsByRef(ctx, profileRef)
		if err != nil {
			return err
		}
		if current.IsDefault {
			return ErrDefaultProfileDelete
		}
		return q.DeleteLimitProfile(ctx, current.ProfileRef)
	})
	if err != nil {
		return deleteProfileError(err)
	}
	return nil
}

// AssignProfile assigns an active profile to a workspace and returns the workspace's quotas.
func (s *Service) AssignProfile(ctx context.Context, slug, profileRef string) (View, error) {
	profileRef, err := api.ResourceRef("profile_ref", profileRef)
	if err != nil {
		return View{}, err
	}
	workspace, err := s.workspace(ctx, slug)
	if errors.Is(err, tenant.ErrNotFound) {
		return View{}, ErrAssignmentNotFound
	}
	if err != nil {
		return View{}, err
	}
	profile, err := s.store.GetLimitProfileByRef(ctx, profileRef)
	if errors.Is(err, pgx.ErrNoRows) {
		return View{}, ErrAssignmentNotFound
	}
	if err != nil {
		return View{}, fmt.Errorf("quota: read profile for assignment: %w", err)
	}
	if !profile.IsActive {
		return View{}, ErrProfileInactive
	}
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		_, err := q.SetTenantLimitProfile(ctx, db.SetTenantLimitProfileParams{
			TenantID: workspace.ID, ProfileRef: profileRef,
		})
		return err
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return View{}, ErrProfileInactive
	case err != nil:
		return View{}, fmt.Errorf("quota: assign profile: %w", err)
	}
	return s.Quotas(ctx, workspace.ID, workspace.Slug)
}

// Overrides returns a workspace's overrides, empty when it has none.
func (s *Service) Overrides(ctx context.Context, slug string) (Overrides, error) {
	workspace, err := s.workspace(ctx, slug)
	if err != nil {
		return Overrides{}, err
	}
	spamScan, err := s.inboundSpamScan(ctx, workspace.ID)
	if err != nil {
		return Overrides{}, err
	}
	overrides := Overrides{TenantID: workspace.ID, TenantSlug: workspace.Slug, InboundSpamScan: spamScan}
	row, err := s.store.GetTenantLimitOverrides(ctx, workspace.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return overrides, nil
	}
	if err != nil {
		return Overrides{}, fmt.Errorf("quota: read overrides: %w", err)
	}
	overrides.Limits = patchFromOverride(row)
	return overrides, nil
}

// OverridesUpdate is a replacement of a workspace's overrides. SpamScan, when set, also sets the
// workspace's inbound_spam_scan feature, recorded as changed by UpdatedBy; when nil the feature is
// left as it is, since a hosted product may manage it.
type OverridesUpdate struct {
	Limits    limitPatch
	SpamScan  *bool
	UpdatedBy string
}

// PutOverrides replaces a workspace's overrides.
func (s *Service) PutOverrides(ctx context.Context, slug string, update OverridesUpdate) (Overrides, error) {
	workspace, err := s.workspace(ctx, slug)
	if err != nil {
		return Overrides{}, err
	}
	if err := validatePatch(update.Limits); err != nil {
		return Overrides{}, err
	}
	var row db.TenantLimitOverride
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		row, err = q.UpsertTenantLimitOverrides(ctx, overrideParams(workspace.ID, update.Limits))
		if err != nil || update.SpamScan == nil {
			return err
		}
		_, err = q.SetTenantFeature(ctx, db.SetTenantFeatureParams{
			TenantID: workspace.ID, Feature: featureInboundSpamScan, Enabled: *update.SpamScan, UpdatedBy: update.UpdatedBy,
		})
		return err
	})
	if err != nil {
		return Overrides{}, fmt.Errorf("quota: replace overrides: %w", err)
	}
	spamScan, err := s.inboundSpamScan(ctx, workspace.ID)
	if err != nil {
		return Overrides{}, err
	}
	return Overrides{TenantID: workspace.ID, TenantSlug: workspace.Slug, Limits: patchFromOverride(row), InboundSpamScan: spamScan}, nil
}

// DeleteOverrides removes a workspace's limit overrides. Its inbound_spam_scan feature is left as
// it is: it has no profile value to fall back to.
func (s *Service) DeleteOverrides(ctx context.Context, slug string) error {
	workspace, err := s.workspace(ctx, slug)
	if err != nil {
		return err
	}
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		return q.DeleteTenantLimitOverrides(ctx, workspace.ID)
	})
	if err != nil {
		return fmt.Errorf("quota: delete overrides: %w", err)
	}
	return nil
}

// workspace reads the workspace a platform operation names by slug.
func (s *Service) workspace(ctx context.Context, slug string) (db.Tenant, error) {
	row, err := s.store.GetTenantBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Tenant{}, tenant.ErrNotFound
	}
	if err != nil {
		return db.Tenant{}, fmt.Errorf("quota: read workspace: %w", err)
	}
	return row, nil
}

// createProfileError maps a failed create to the resource's errors.
func createProfileError(err error) error {
	switch {
	case api.IsUniqueViolation(err), isCheckViolation(err, "limit_profile_default_must_be_active"):
		return ErrProfileConflict
	case isCheckViolation(err, anyConstraint):
		return api.Invalid("invalid guardrail profile limits")
	default:
		return fmt.Errorf("quota: create profile: %w", err)
	}
}

// updateProfileError maps a failed update to the resource's errors.
func updateProfileError(err error) error {
	switch {
	case errors.Is(err, ErrDefaultProfile):
		return err
	case errors.Is(err, pgx.ErrNoRows):
		return ErrProfileNotFound
	case api.IsUniqueViolation(err):
		return ErrDefaultProfileSet
	case isCheckViolation(err, "limit_profile_default_must_be_active"):
		return ErrDefaultProfile
	case isCheckViolation(err, anyConstraint):
		return api.Invalid("invalid guardrail profile limits")
	default:
		return fmt.Errorf("quota: update profile: %w", err)
	}
}

// deleteProfileError maps a failed delete to the resource's errors.
func deleteProfileError(err error) error {
	switch {
	case errors.Is(err, ErrDefaultProfileDelete):
		return err
	case errors.Is(err, pgx.ErrNoRows):
		return ErrProfileNotFound
	case isForeignKeyViolation(err):
		return ErrProfileAssigned
	default:
		return fmt.Errorf("quota: delete profile: %w", err)
	}
}

// anyConstraint matches a check violation whatever its name.
const anyConstraint = ""

// isCheckViolation reports whether err is a check-constraint violation, of the named constraint or
// of any when name is empty.
func isCheckViolation(err error, name string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23514" && (name == anyConstraint || pgErr.ConstraintName == name)
}

// isForeignKeyViolation reports whether err is a foreign-key violation.
func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}
