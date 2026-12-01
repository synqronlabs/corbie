package inboundroute

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	db "corbie.sh/store/postgres/gen"
)

// quotaResource is one resource creation a workspace's limit profile bounds.
type quotaResource int

const (
	// quotaDomains bounds the workspace's domains, which onboarding an inbound route can add.
	quotaDomains quotaResource = iota
	// quotaInboundRoutes bounds the workspace's inbound routes.
	quotaInboundRoutes
)

// quotaQueries reads the workspace's effective limits and current usage. *db.Queries implements it.
type quotaQueries interface {
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
}

// checkQuota fails when one more resource would exceed the workspace's limit. A negative limit is
// unlimited, which is the default profile's value.
func checkQuota(ctx context.Context, q quotaQueries, tenantID uuid.UUID, resource quotaResource) error {
	limits, err := q.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("inboundroute: read quota limits: %w", err)
	}
	usage, err := q.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("inboundroute: read quota usage: %w", err)
	}
	limit, used := limitAndUsage(limits, usage, resource)
	if limit < 0 || used+1 <= int64(limit) {
		return nil
	}
	if resource == quotaDomains {
		return ErrDomainQuotaExceeded
	}
	return ErrQuotaExceeded
}

// limitAndUsage picks the resource's limit and current usage from the quota rows.
func limitAndUsage(limits db.GetEffectiveTenantQuotasRow, usage db.GetTenantQuotaUsageRow, resource quotaResource) (int32, int64) {
	if resource == quotaDomains {
		return limits.MaxDomains, usage.Domains
	}
	return limits.MaxInboundRoutes, usage.InboundRoutes
}
