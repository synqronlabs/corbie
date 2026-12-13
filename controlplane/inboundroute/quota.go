// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package inboundroute

import (
	"context"
	"fmt"

	"uuid"

	"corbie.sh/quota"
)

// quotaResource is one resource creation a workspace's limit profile bounds.
type quotaResource int

const (
	// quotaDomains bounds the workspace's domains, which onboarding an inbound route can add.
	quotaDomains quotaResource = iota
	// quotaInboundRoutes bounds the workspace's inbound routes.
	quotaInboundRoutes
)

// checkQuota fails when one more resource would exceed the workspace's limit.
func checkQuota(ctx context.Context, q quota.Queries, tenantID uuid.UUID, resource quotaResource) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("inboundroute: build quota enforcer: %w", err)
	}
	switch resource {
	case quotaDomains:
		err = enforcer.CheckDomainCreate(ctx, tenantID)
	case quotaInboundRoutes:
		err = enforcer.CheckInboundRouteCreate(ctx, tenantID)
	}
	if err == nil {
		return nil
	}
	if quota.IsExceeded(err) {
		if resource == quotaDomains {
			return ErrDomainQuotaExceeded
		}
		return ErrQuotaExceeded
	}
	return fmt.Errorf("inboundroute: check quota: %w", err)
}
