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
	db "corbie.sh/store/postgres/gen"
)

// Operation is a control-plane operation's default rate limit.
type Operation struct {
	OperationID string
	Policy      RequestPolicy
}

// TenantOperation is a workspace's effective rate limit for one operation. Override is nil when
// the workspace stores no override, in which case Effective repeats Inherited.
type TenantOperation struct {
	TenantID    uuid.UUID
	TenantSlug  string
	OperationID string
	Override    *RequestPolicy
	Inherited   RequestPolicy
	Effective   RequestPolicy
	Source      string
}

// Effective returns the policy an operation enforces for a workspace, or for every caller when
// tenantID is nil. The second result is false when the operation has no default limit, which is
// how the request middleware leaves an unseeded operation unthrottled.
func (s *Service) Effective(ctx context.Context, operationID string, tenantID *uuid.UUID) (RequestPolicy, bool, error) {
	base, err := s.store.GetControlPlaneOperationRateLimit(ctx, operationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return RequestPolicy{}, false, nil
	}
	if err != nil {
		return RequestPolicy{}, false, fmt.Errorf("ratelimit: read operation rate limit: %w", err)
	}
	policy := RequestPolicy{RequestsPerMinute: base.RequestsPerMinute, Burst: base.Burst}
	if tenantID == nil || *tenantID == uuid.Nil() {
		return policy, true, nil
	}
	override, found, err := s.tenantOperationOverride(ctx, *tenantID, operationID)
	if err != nil {
		return RequestPolicy{}, false, err
	}
	if found {
		policy = RequestPolicy{RequestsPerMinute: override.RequestsPerMinute, Burst: override.Burst}
	}
	return policy, true, nil
}

// ListOperations returns every operation that has a default rate limit, in operation id order.
func (s *Service) ListOperations(ctx context.Context) ([]Operation, error) {
	rows, err := s.store.ListControlPlaneOperationRateLimits(ctx)
	if err != nil {
		return nil, fmt.Errorf("ratelimit: list operation rate limits: %w", err)
	}
	out := make([]Operation, len(rows))
	for i, row := range rows {
		out[i] = operationFromRow(row)
	}
	return out, nil
}

// Operation returns one operation's default rate limit.
func (s *Service) Operation(ctx context.Context, operationID string) (Operation, error) {
	row, err := s.store.GetControlPlaneOperationRateLimit(ctx, operationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Operation{}, ErrOperationNotFound
	}
	if err != nil {
		return Operation{}, fmt.Errorf("ratelimit: read operation rate limit: %w", err)
	}
	return operationFromRow(row), nil
}

// SetOperation replaces an operation's default rate limit. Only a tenant-bound operation can carry
// one, because a tenant override is only meaningful for an operation that names a workspace.
func (s *Service) SetOperation(ctx context.Context, operationID string, policy RequestPolicy) (Operation, error) {
	if !supportsTenantRateLimits(operationID) {
		return Operation{}, ErrOperationNotRateLimitable
	}
	if err := validateRequestPolicy(policy); err != nil {
		return Operation{}, err
	}
	row, err := s.store.UpsertControlPlaneOperationRateLimit(ctx, db.UpsertControlPlaneOperationRateLimitParams{
		OperationID: operationID, RequestsPerMinute: policy.RequestsPerMinute, Burst: policy.Burst,
	})
	if err != nil {
		return Operation{}, fmt.Errorf("ratelimit: update operation rate limit: %w", err)
	}
	return operationFromRow(row), nil
}

// DeleteOperation removes an operation's default rate limit and, by the table's cascade, every
// workspace override for it. Deletion is idempotent.
func (s *Service) DeleteOperation(ctx context.Context, operationID string) error {
	if err := s.store.DeleteControlPlaneOperationRateLimit(ctx, operationID); err != nil {
		return fmt.Errorf("ratelimit: delete operation rate limit: %w", err)
	}
	return nil
}

// TenantOperation reports a workspace's effective rate limit for an operation.
func (s *Service) TenantOperation(ctx context.Context, slug, operationID string) (TenantOperation, error) {
	workspace, err := s.workspace(ctx, slug)
	if err != nil {
		return TenantOperation{}, err
	}
	base, err := s.operationRow(ctx, operationID)
	if err != nil {
		return TenantOperation{}, err
	}
	override, found, err := s.tenantOperationOverride(ctx, workspace.ID, operationID)
	if err != nil {
		return TenantOperation{}, err
	}
	return tenantOperationFromRows(workspace, base, override, found), nil
}

// SetTenantOperation replaces a workspace's override for an operation. The override replaces the
// operation default and may raise or lower it.
func (s *Service) SetTenantOperation(ctx context.Context, slug, operationID string, policy RequestPolicy) (TenantOperation, error) {
	if !supportsTenantRateLimits(operationID) {
		return TenantOperation{}, ErrOperationNotRateLimitable
	}
	if err := validateRequestPolicy(policy); err != nil {
		return TenantOperation{}, err
	}
	workspace, err := s.workspace(ctx, slug)
	if err != nil {
		return TenantOperation{}, err
	}
	override, err := s.store.UpsertTenantControlPlaneOperationRateLimitOverride(ctx, db.UpsertTenantControlPlaneOperationRateLimitOverrideParams{
		TenantID: workspace.ID, OperationID: operationID,
		RequestsPerMinute: policy.RequestsPerMinute, Burst: policy.Burst,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return TenantOperation{}, ErrOperationNotFound
	}
	if err != nil {
		return TenantOperation{}, fmt.Errorf("ratelimit: update tenant operation rate limit: %w", err)
	}
	base, err := s.operationRow(ctx, operationID)
	if err != nil {
		return TenantOperation{}, err
	}
	return tenantOperationFromRows(workspace, base, override, true), nil
}

// DeleteTenantOperation removes a workspace's operation override, restoring the operation default.
// Deletion is idempotent.
func (s *Service) DeleteTenantOperation(ctx context.Context, slug, operationID string) error {
	workspace, err := s.workspace(ctx, slug)
	if err != nil {
		return err
	}
	if err := s.store.DeleteTenantControlPlaneOperationRateLimitOverride(ctx, db.DeleteTenantControlPlaneOperationRateLimitOverrideParams{
		TenantID: workspace.ID, OperationID: operationID,
	}); err != nil {
		return fmt.Errorf("ratelimit: delete tenant operation rate limit: %w", err)
	}
	return nil
}

// workspace resolves the workspace a platform operation names.
func (s *Service) workspace(ctx context.Context, slug string) (db.Tenant, error) {
	row, err := s.store.GetTenantBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Tenant{}, tenant.ErrNotFound
	}
	if err != nil {
		return db.Tenant{}, fmt.Errorf("ratelimit: read workspace %q: %w", slug, err)
	}
	return row, nil
}

// operationRow reads an operation's default, which a workspace override must have.
func (s *Service) operationRow(ctx context.Context, operationID string) (db.ControlPlaneOperationRateLimit, error) {
	row, err := s.store.GetControlPlaneOperationRateLimit(ctx, operationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.ControlPlaneOperationRateLimit{}, ErrOperationNotFound
	}
	if err != nil {
		return db.ControlPlaneOperationRateLimit{}, fmt.Errorf("ratelimit: read operation rate limit: %w", err)
	}
	return row, nil
}

// tenantOperationOverride reads a workspace's override for an operation; absence is not an error.
func (s *Service) tenantOperationOverride(ctx context.Context, tenantID uuid.UUID, operationID string) (db.TenantControlPlaneOperationRateLimitOverride, bool, error) {
	row, err := s.store.GetTenantControlPlaneOperationRateLimitOverride(ctx, db.GetTenantControlPlaneOperationRateLimitOverrideParams{
		TenantID: tenantID, OperationID: operationID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.TenantControlPlaneOperationRateLimitOverride{}, false, nil
	}
	if err != nil {
		return db.TenantControlPlaneOperationRateLimitOverride{}, false, fmt.Errorf("ratelimit: read tenant operation rate limit: %w", err)
	}
	return row, true, nil
}

// operationFromRow types an operation's default.
func operationFromRow(row db.ControlPlaneOperationRateLimit) Operation {
	return Operation{
		OperationID: row.OperationID,
		Policy:      RequestPolicy{RequestsPerMinute: row.RequestsPerMinute, Burst: row.Burst},
	}
}

// tenantOperationFromRows types a workspace's effective operation rate limit.
func tenantOperationFromRows(
	workspace db.Tenant,
	base db.ControlPlaneOperationRateLimit,
	override db.TenantControlPlaneOperationRateLimitOverride,
	found bool,
) TenantOperation {
	inherited := RequestPolicy{RequestsPerMinute: base.RequestsPerMinute, Burst: base.Burst}
	out := TenantOperation{
		TenantID: workspace.ID, TenantSlug: workspace.Slug, OperationID: base.OperationID,
		Inherited: inherited, Effective: inherited, Source: sourceDefault,
	}
	if found {
		effective := RequestPolicy{RequestsPerMinute: override.RequestsPerMinute, Burst: override.Burst}
		out.Override = &effective
		out.Effective = effective
		out.Source = sourceTenant
	}
	return out
}
