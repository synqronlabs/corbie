// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"context"
	"fmt"

	"uuid"

	"corbie.sh/quota"
)

// checkSetQuota fails when one more recipient set would pass the workspace's limit.
func checkSetQuota(ctx context.Context, q quota.Queries, tenantID uuid.UUID) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("recipientset: build quota enforcer: %w", err)
	}
	if err := enforcer.CheckRecipientSetCreate(ctx, tenantID); err != nil {
		return setQuotaError(err)
	}
	return nil
}

// checkMemberQuota fails when adding increment members would pass either the workspace's total
// member limit or the set's own.
func checkMemberQuota(ctx context.Context, q quota.Queries, tenantID, recipientSetID uuid.UUID, increment int64) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("recipientset: build quota enforcer: %w", err)
	}
	if err := enforcer.CheckRecipientSetMembersCreate(ctx, tenantID, recipientSetID, increment); err != nil {
		return memberQuotaError(err)
	}
	return nil
}

// setQuotaError maps the shared enforcer's refusal to the set's problem code.
func setQuotaError(err error) error {
	if quota.IsExceeded(err) {
		return ErrSetQuotaExceeded
	}
	return fmt.Errorf("recipientset: check set quota: %w", err)
}

// memberQuotaError maps the shared enforcer's refusal to the set's problem code.
func memberQuotaError(err error) error {
	if quota.IsExceeded(err) {
		return ErrMemberQuotaExceeded
	}
	return fmt.Errorf("recipientset: check member quota: %w", err)
}
