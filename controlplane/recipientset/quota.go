package recipientset

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	db "corbie.sh/store/postgres/gen"
)

// quotaStore reads the limits a recipient-set write checks and the counts it compares them with.
// *db.Queries and a transaction's db.Querier implement it.
type quotaStore interface {
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
	CountRecipientSetMembers(ctx context.Context, recipientSetID uuid.UUID) (int64, error)
}

// checkSetQuota fails when one more recipient set would pass the workspace's limit.
func checkSetQuota(ctx context.Context, q quotaStore, tenantID uuid.UUID) error {
	quotas, usage, err := quotasAndUsage(ctx, q, tenantID)
	if err != nil {
		return err
	}
	return enforceQuota(ErrSetQuotaExceeded, "recipient_sets", quotas.MaxRecipientSets, usage.RecipientSets, 1)
}

// checkMemberQuota fails when adding increment members would pass either the workspace's total
// member limit or the set's own.
func checkMemberQuota(ctx context.Context, q quotaStore, tenantID, recipientSetID uuid.UUID, increment int64) error {
	if increment <= 0 {
		return nil
	}
	quotas, usage, err := quotasAndUsage(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if err := enforceQuota(ErrMemberQuotaExceeded, "recipient_set_members", quotas.MaxRecipientSetMembers, usage.RecipientSetMembers, increment); err != nil {
		return err
	}
	count, err := q.CountRecipientSetMembers(ctx, recipientSetID)
	if err != nil {
		return fmt.Errorf("recipientset: count members: %w", err)
	}
	return enforceQuota(ErrMemberQuotaExceeded, "recipient_set_members_per_set", quotas.MaxRecipientSetMembersPerSet, count, increment)
}

// quotasAndUsage reads the effective limits and the workspace's current usage.
func quotasAndUsage(ctx context.Context, q quotaStore, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, db.GetTenantQuotaUsageRow, error) {
	quotas, err := q.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return db.GetEffectiveTenantQuotasRow{}, db.GetTenantQuotaUsageRow{}, fmt.Errorf("recipientset: read limits: %w", err)
	}
	usage, err := q.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return db.GetEffectiveTenantQuotasRow{}, db.GetTenantQuotaUsageRow{}, fmt.Errorf("recipientset: read usage: %w", err)
	}
	return quotas, usage, nil
}

// enforceQuota applies a limit the way the limits contract states it: a negative limit is
// unlimited, and a write may reach the limit but not pass it. The quota name and the counts are
// carried for the log line, never for the caller.
func enforceQuota(exceeded error, quota string, limit int32, usage, increment int64) error {
	if limit < 0 || increment <= 0 {
		return nil
	}
	if usage+increment <= int64(limit) {
		return nil
	}
	return fmt.Errorf("%w: %s (usage %d, limit %d)", exceeded, quota, usage, limit)
}
