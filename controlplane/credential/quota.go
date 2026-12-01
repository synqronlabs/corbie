package credential

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	db "corbie.sh/store/postgres/gen"
)

// checkQuota refuses a credential that would exceed the workspace's or the listener's limit. A
// negative limit is unlimited.
func checkQuota(ctx context.Context, q db.Querier, tenantID, listenerID uuid.UUID) error {
	quotas, err := q.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("credential: read quota: %w", err)
	}
	usage, err := q.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("credential: read quota usage: %w", err)
	}
	if exceeds(quotas.MaxListenerCredentials, usage.ListenerCredentials) {
		return ErrQuotaExceeded
	}
	perListener, err := q.CountListenerCredentialsByListener(ctx, listenerID)
	if err != nil {
		return fmt.Errorf("credential: count listener credentials: %w", err)
	}
	if exceeds(quotas.MaxListenerCredentialsPerListener, perListener) {
		return ErrQuotaExceeded
	}
	return nil
}

// exceeds reports whether one more credential would pass a limit; a negative limit is unlimited.
func exceeds(limit int32, usage int64) bool {
	return limit >= 0 && usage+1 > int64(limit)
}
