// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package credential

import (
	"context"
	"fmt"

	"uuid"

	"corbie.sh/quota"
	db "corbie.sh/store/postgres/gen"
)

// checkQuota refuses a credential that would exceed the workspace's or the listener's limit.
func checkQuota(ctx context.Context, q db.Querier, tenantID, listenerID uuid.UUID) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("credential: build quota enforcer: %w", err)
	}
	if err := enforcer.CheckListenerCredentialCreate(ctx, tenantID, listenerID); err != nil {
		if quota.IsExceeded(err) {
			return ErrQuotaExceeded
		}
		return fmt.Errorf("credential: check quota: %w", err)
	}
	return nil
}
