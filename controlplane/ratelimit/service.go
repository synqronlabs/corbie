// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/mail/mailfacts"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the rate-limit operations read and write. *db.Queries implements it.
type Store interface {
	GetGlobalMTARateLimitOverride(ctx context.Context) (db.GlobalMtaRateLimitOverride, error)
	UpsertGlobalMTARateLimitOverride(ctx context.Context, arg db.UpsertGlobalMTARateLimitOverrideParams) (db.GlobalMtaRateLimitOverride, error)
	DeleteGlobalMTARateLimitOverride(ctx context.Context) error

	GetTenantMTARateLimitOverride(ctx context.Context, tenantID uuid.UUID) (db.TenantMtaRateLimitOverride, error)
	UpsertTenantMTARateLimitOverride(ctx context.Context, arg db.UpsertTenantMTARateLimitOverrideParams) (db.TenantMtaRateLimitOverride, error)
	DeleteTenantMTARateLimitOverride(ctx context.Context, tenantID uuid.UUID) error

	GetMTARateLimitOverridesForListener(ctx context.Context, id uuid.UUID) (db.GetMTARateLimitOverridesForListenerRow, error)
	UpsertListenerMTARateLimitOverride(ctx context.Context, arg db.UpsertListenerMTARateLimitOverrideParams) (db.ListenerMtaRateLimitOverride, error)
	DeleteListenerMTARateLimitOverride(ctx context.Context, listenerID uuid.UUID) error

	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
	GetTenantBySlug(ctx context.Context, slug string) (db.Tenant, error)

	ListControlPlaneOperationRateLimits(ctx context.Context) ([]db.ControlPlaneOperationRateLimit, error)
	GetControlPlaneOperationRateLimit(ctx context.Context, operationID string) (db.ControlPlaneOperationRateLimit, error)
	UpsertControlPlaneOperationRateLimit(ctx context.Context, arg db.UpsertControlPlaneOperationRateLimitParams) (db.ControlPlaneOperationRateLimit, error)
	DeleteControlPlaneOperationRateLimit(ctx context.Context, operationID string) error
	GetTenantControlPlaneOperationRateLimitOverride(ctx context.Context, arg db.GetTenantControlPlaneOperationRateLimitOverrideParams) (db.TenantControlPlaneOperationRateLimitOverride, error)
	UpsertTenantControlPlaneOperationRateLimitOverride(ctx context.Context, arg db.UpsertTenantControlPlaneOperationRateLimitOverrideParams) (db.TenantControlPlaneOperationRateLimitOverride, error)
	DeleteTenantControlPlaneOperationRateLimitOverride(ctx context.Context, arg db.DeleteTenantControlPlaneOperationRateLimitOverrideParams) error
}

// Options are what a Service is built from.
type Options struct {
	Store Store
}

// Service holds the rate-limit operations.
type Service struct {
	store Store
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil {
		return nil, errors.New("ratelimit: store is required")
	}
	return &Service{store: opts.Store}, nil
}

// Override is an MTA rate limit at one scope and the policies around it. Override is nil when the
// scope stores no override, in which case Effective repeats Inherited.
type Override struct {
	Scope      string
	TenantID   uuid.UUID
	ListenerID uuid.UUID
	Override   *Policy
	Inherited  Policy
	Effective  Policy
	Source     string
}

// GlobalOverride reports the global override and what it inherits. A missing override is not an
// error: the contract reports the default policy and a null override.
func (s *Service) GlobalOverride(ctx context.Context) (Override, error) {
	stored, found, err := s.global(ctx)
	if err != nil {
		return Override{}, err
	}
	base := defaultPolicy()
	return Override{
		Scope: scopeGlobal, Override: policyOrNil(stored, found), Inherited: base,
		Effective: effectivePolicy(base, stored, found), Source: effectiveSource(sourceDefault, sourceGlobal, found),
	}, nil
}

// SetGlobalOverride replaces the global override. A global override is the widest policy, so it
// is not compared with anything.
func (s *Service) SetGlobalOverride(ctx context.Context, policy Policy) (Override, error) {
	if err := validatePolicy(policy); err != nil {
		return Override{}, err
	}
	row, err := s.store.UpsertGlobalMTARateLimitOverride(ctx, db.UpsertGlobalMTARateLimitOverrideParams{
		MessageRatePerMinute:   policy.MessageRatePerMinute,
		RecipientRatePerMinute: policy.RecipientRatePerMinute,
		TaskRatePerMinute:      policy.TaskRatePerMinute,
		Burst:                  policy.Burst,
		MaxConcurrency:         policy.MaxConcurrency,
	})
	if err != nil {
		return Override{}, fmt.Errorf("ratelimit: update global MTA override: %w", err)
	}
	stored := policyFromGlobal(row)
	return Override{
		Scope: scopeGlobal, Override: &stored, Inherited: defaultPolicy(),
		Effective: stored, Source: sourceGlobal,
	}, nil
}

// DeleteGlobalOverride removes the global override. Deletion is idempotent.
func (s *Service) DeleteGlobalOverride(ctx context.Context) error {
	if err := s.store.DeleteGlobalMTARateLimitOverride(ctx); err != nil {
		return fmt.Errorf("ratelimit: delete global MTA override: %w", err)
	}
	return nil
}

// TenantOverride reports a workspace's override and the policy it inherits: the global override or
// default, narrowed by the workspace's guardrail.
func (s *Service) TenantOverride(ctx context.Context, t tenant.Tenant) (Override, error) {
	parent, source, err := s.tenantParent(ctx, t.ID)
	if err != nil {
		return Override{}, err
	}
	stored, found, err := s.tenant(ctx, t.ID)
	if err != nil {
		return Override{}, err
	}
	effective := inheritedOrStricter(parent, stored, found)
	if found {
		source = sourceIfContributes(source, sourceTenant, parent, effective)
	}
	return Override{
		Scope: scopeTenant, TenantID: t.ID, Override: policyOrNil(stored, found),
		Inherited: parent, Effective: effective, Source: source,
	}, nil
}

// SetTenantOverride replaces a workspace's override. The override may only narrow the guardrail it
// inherits; a value above it is ErrMessageRateTooHigh and its siblings.
func (s *Service) SetTenantOverride(ctx context.Context, t tenant.Tenant, policy Policy) (Override, error) {
	if err := validatePolicy(policy); err != nil {
		return Override{}, err
	}
	parent, source, err := s.tenantParent(ctx, t.ID)
	if err != nil {
		return Override{}, err
	}
	if err := validateNotLooser(policy, parent); err != nil {
		return Override{}, err
	}
	row, err := s.store.UpsertTenantMTARateLimitOverride(ctx, db.UpsertTenantMTARateLimitOverrideParams{
		TenantID:               t.ID,
		MessageRatePerMinute:   policy.MessageRatePerMinute,
		RecipientRatePerMinute: policy.RecipientRatePerMinute,
		TaskRatePerMinute:      policy.TaskRatePerMinute,
		Burst:                  policy.Burst,
		MaxConcurrency:         policy.MaxConcurrency,
	})
	if err != nil {
		return Override{}, fmt.Errorf("ratelimit: update tenant MTA override: %w", err)
	}
	stored := policyFromTenant(row)
	effective := clamp(parent, stored)
	return Override{
		Scope: scopeTenant, TenantID: t.ID, Override: &stored, Inherited: parent,
		Effective: effective, Source: sourceIfContributes(source, sourceTenant, parent, effective),
	}, nil
}

// DeleteTenantOverride removes a workspace's override. Deletion is idempotent.
func (s *Service) DeleteTenantOverride(ctx context.Context, t tenant.Tenant) error {
	if err := s.store.DeleteTenantMTARateLimitOverride(ctx, t.ID); err != nil {
		return fmt.Errorf("ratelimit: delete tenant MTA override: %w", err)
	}
	return nil
}

// ListenerOverride reports a listener's override and what it inherits: the workspace's policy.
func (s *Service) ListenerOverride(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) (Override, error) {
	listener, err := s.mtaListener(ctx, t, listenerID)
	if err != nil {
		return Override{}, err
	}
	row, err := s.listenerRow(ctx, listener.ID)
	if err != nil {
		return Override{}, err
	}
	parent, source := listenerParent(row)
	stored, found := listenerPolicy(row)
	effective := parent
	if found {
		effective = clamp(parent, stored)
		source = sourceIfContributes(source, sourceListener, parent, effective)
	}
	return Override{
		Scope: scopeListener, TenantID: t.ID, ListenerID: listener.ID, Override: policyOrNil(stored, found),
		Inherited: parent, Effective: effective, Source: source,
	}, nil
}

// SetListenerOverride replaces a listener's override. The override may only narrow the workspace's
// policy; a value above it is ErrMessageRateTooHigh and its siblings.
func (s *Service) SetListenerOverride(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID, policy Policy) (Override, error) {
	listener, err := s.mtaListener(ctx, t, listenerID)
	if err != nil {
		return Override{}, err
	}
	if err := validatePolicy(policy); err != nil {
		return Override{}, err
	}
	row, err := s.listenerRow(ctx, listener.ID)
	if err != nil {
		return Override{}, err
	}
	parent, source := listenerParent(row)
	if err := validateNotLooser(policy, parent); err != nil {
		return Override{}, err
	}
	stored, err := s.store.UpsertListenerMTARateLimitOverride(ctx, db.UpsertListenerMTARateLimitOverrideParams{
		ListenerID:             listener.ID,
		TenantID:               t.ID,
		MessageRatePerMinute:   policy.MessageRatePerMinute,
		RecipientRatePerMinute: policy.RecipientRatePerMinute,
		TaskRatePerMinute:      policy.TaskRatePerMinute,
		Burst:                  policy.Burst,
		MaxConcurrency:         policy.MaxConcurrency,
	})
	if err != nil {
		return Override{}, fmt.Errorf("ratelimit: update listener MTA override: %w", err)
	}
	override := policyFromListener(stored)
	effective := clamp(parent, override)
	return Override{
		Scope: scopeListener, TenantID: t.ID, ListenerID: listener.ID, Override: &override,
		Inherited: parent, Effective: effective,
		Source: sourceIfContributes(source, sourceListener, parent, effective),
	}, nil
}

// DeleteListenerOverride removes a listener's override. Deletion is idempotent.
func (s *Service) DeleteListenerOverride(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) error {
	listener, err := s.mtaListener(ctx, t, listenerID)
	if err != nil {
		return err
	}
	if err := s.store.DeleteListenerMTARateLimitOverride(ctx, listener.ID); err != nil {
		return fmt.Errorf("ratelimit: delete listener MTA override: %w", err)
	}
	return nil
}

// global reads the global override; absence is not an error.
func (s *Service) global(ctx context.Context) (Policy, bool, error) {
	row, err := s.store.GetGlobalMTARateLimitOverride(ctx)
	if errors.Is(err, pgx.ErrNoRows) {
		return Policy{}, false, nil
	}
	if err != nil {
		return Policy{}, false, fmt.Errorf("ratelimit: read global MTA override: %w", err)
	}
	return policyFromGlobal(row), true, nil
}

// tenant reads a workspace's override; absence is not an error.
func (s *Service) tenant(ctx context.Context, tenantID uuid.UUID) (Policy, bool, error) {
	row, err := s.store.GetTenantMTARateLimitOverride(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Policy{}, false, nil
	}
	if err != nil {
		return Policy{}, false, fmt.Errorf("ratelimit: read tenant MTA override: %w", err)
	}
	return policyFromTenant(row), true, nil
}

// tenantParent is what a workspace override inherits: the global policy narrowed by the workspace's
// guardrail, and the source that contributes the tightening.
func (s *Service) tenantParent(ctx context.Context, tenantID uuid.UUID) (Policy, string, error) {
	global, found, err := s.global(ctx)
	if err != nil {
		return Policy{}, "", err
	}
	base := effectivePolicy(defaultPolicy(), global, found)
	source := effectiveSource(sourceDefault, sourceGlobal, found)
	row, err := s.store.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return Policy{}, "", fmt.Errorf("ratelimit: read tenant guardrail: %w", err)
	}
	parent := clamp(base, policyFromQuotas(row))
	return parent, sourceIfContributes(source, sourceGuardrail, base, parent), nil
}

// listenerRow reads a listener's combined global, guardrail, tenant, and listener policies.
func (s *Service) listenerRow(ctx context.Context, listenerID uuid.UUID) (db.GetMTARateLimitOverridesForListenerRow, error) {
	row, err := s.store.GetMTARateLimitOverridesForListener(ctx, listenerID)
	if err != nil {
		return db.GetMTARateLimitOverridesForListenerRow{}, fmt.Errorf("ratelimit: read listener MTA overrides: %w", err)
	}
	return row, nil
}

// mtaListener resolves a listener in the workspace and refuses one that is not for inbound mail.
func (s *Service) mtaListener(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) (db.Listener, error) {
	row, err := s.store.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: listenerID, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Listener{}, ErrListenerNotFound
	}
	if err != nil {
		return db.Listener{}, fmt.Errorf("ratelimit: read listener: %w", err)
	}
	if row.ListenerType != mailfacts.ListenerMTA {
		return db.Listener{}, ErrListenerNotMTA
	}
	return row, nil
}
