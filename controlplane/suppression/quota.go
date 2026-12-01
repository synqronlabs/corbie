package suppression

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	db "corbie.sh/store/postgres/gen"
)

// checkQuota refuses a manual suppression when the workspace is at its manual suppression limit. A
// negative limit is unlimited, which is the default profile's value.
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
