package webhook

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	db "corbie.sh/store/postgres/gen"
)

// quotaQueries reads a workspace's webhook endpoint limit and how many it has.
type quotaQueries interface {
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
}

// checkQuota refuses an endpoint that would exceed the workspace's limit. A negative limit is
// unlimited.
func checkQuota(ctx context.Context, q quotaQueries, tenantID uuid.UUID) error {
	quotas, err := q.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("webhook: read quota: %w", err)
	}
	usage, err := q.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("webhook: read quota usage: %w", err)
	}
	if exceeds(quotas.MaxHTTPEndpoints, usage.HTTPEndpoints) {
		return ErrQuotaExceeded
	}
	return nil
}

// exceeds reports whether one more endpoint would pass a limit; a negative limit is unlimited.
func exceeds(limit int32, usage int64) bool {
	return limit >= 0 && usage+1 > int64(limit)
}
