package webhook

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"corbie.sh/quota"
	db "corbie.sh/store/postgres/gen"
)

// checkQuota refuses an endpoint that would exceed the workspace's limit.
func checkQuota(ctx context.Context, q db.Querier, tenantID uuid.UUID) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("webhook: build quota enforcer: %w", err)
	}
	if err := enforcer.CheckWebhookEndpointCreate(ctx, tenantID); err != nil {
		if quota.IsExceeded(err) {
			return ErrQuotaExceeded
		}
		return fmt.Errorf("webhook: check quota: %w", err)
	}
	return nil
}
