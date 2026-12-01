package suppression

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"corbie.sh/quota"
	db "corbie.sh/store/postgres/gen"
)

// checkQuota refuses a manual suppression when the workspace is at its manual suppression limit.
func checkQuota(ctx context.Context, q db.Querier, tenantID uuid.UUID) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("suppression: build quota enforcer: %w", err)
	}
	if err := enforcer.CheckManualSuppressionCreate(ctx, tenantID); err != nil {
		if quota.IsExceeded(err) {
			return ErrQuotaExceeded
		}
		return fmt.Errorf("suppression: check quota: %w", err)
	}
	return nil
}
