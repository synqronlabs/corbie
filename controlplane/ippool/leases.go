package ippool

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

const (
	constraintLeaseRef      = "dedicated_ip_leases_tenant_ref_unique"
	constraintLeasePool     = "dedicated_ip_leases_pool_id_key"
	constraintLeasePrimary  = "dedicated_ip_leases_pkey"
	leasePlacementIncrement = 1
)

// CreateLease gives a workspace a pool of its own. The pool must still be provisioning: a lease is
// what makes the pool dedicated, and it is created before any traffic reaches it. The reference
// routing scripts use is the caller's, or derived from the pool name.
func (s *Service) CreateLease(ctx context.Context, in LeaseInput) (Lease, error) {
	slug := strings.TrimSpace(in.TenantSlug)
	if slug == "" {
		return Lease{}, invalidField("tenant_slug", "tenant_slug is required")
	}
	ref, err := leaseRef(in.Ref)
	if err != nil {
		return Lease{}, err
	}
	var lease Lease
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		lease, err = createLease(ctx, q, slug, in.PoolID, ref)
		return err
	})
	switch {
	case uniqueOn(err, constraintLeaseRef):
		return Lease{}, ErrLeaseRefTaken
	case uniqueOn(err, constraintLeasePool), uniqueOn(err, constraintLeasePrimary):
		return Lease{}, ErrLeasePoolAssigned
	case err != nil:
		return Lease{}, err
	}
	return lease, nil
}

// leaseRef checks a caller's lease reference, or returns empty to derive one.
func leaseRef(value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", nil
	}
	return api.ResourceRef("ref", value)
}

// createLease runs inside the transaction that holds the workspace and the pool, so two requests
// cannot both lease the pool or both pass the same quota.
func createLease(ctx context.Context, q db.Querier, slug string, poolID uuid.UUID, ref string) (Lease, error) {
	tenant, err := q.GetTenantBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, ErrLeaseTargetNotFound
	}
	if err != nil {
		return Lease{}, fmt.Errorf("ippool: read lease workspace: %w", err)
	}
	if _, err := q.LockTenantForDedicatedIPLeaseCreate(ctx, tenant.ID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Lease{}, ErrLeaseTargetNotFound
		}
		return Lease{}, fmt.Errorf("ippool: lock lease workspace: %w", err)
	}
	pool, err := q.GetIPPool(ctx, poolID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, ErrLeaseTargetNotFound
	}
	if err != nil {
		return Lease{}, fmt.Errorf("ippool: read lease pool: %w", err)
	}
	if pool.Status != poolStatusProvisioning {
		return Lease{}, ErrLeasePoolNotProvisioning
	}
	if err := checkLeaseQuota(ctx, q, tenant.ID, poolID); err != nil {
		return Lease{}, err
	}
	if ref == "" {
		if ref, err = q.DeriveDedicatedIPLeaseRef(ctx, db.DeriveDedicatedIPLeaseRefParams{TenantID: tenant.ID, PoolID: poolID}); err != nil {
			return Lease{}, fmt.Errorf("ippool: derive lease reference: %w", err)
		}
	}
	created, err := q.CreateDedicatedIPLease(ctx, db.CreateDedicatedIPLeaseParams{TenantID: tenant.ID, PoolID: poolID, Ref: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, ErrLeasePoolNotProvisioning
	}
	if err != nil {
		return Lease{}, fmt.Errorf("ippool: create lease: %w", err)
	}
	return Lease{TenantID: created.TenantID, TenantSlug: tenant.Slug, PoolID: created.PoolID, Ref: created.Ref}, nil
}

// checkLeaseQuota charges the lease itself and every address the pool already holds, because those
// addresses become the workspace's dedicated addresses when it takes the pool.
func checkLeaseQuota(ctx context.Context, q db.Querier, tenantID, poolID uuid.UUID) error {
	if err := checkQuota(ctx, q, tenantID, quotaLeases, leasePlacementIncrement); err != nil {
		return err
	}
	count, err := q.CountIPAddressesByPool(ctx, pgtype.UUID{Bytes: poolID, Valid: true})
	if err != nil {
		return fmt.Errorf("ippool: count pool addresses: %w", err)
	}
	return checkQuota(ctx, q, tenantID, quotaAddresses, count)
}

// GetLease returns the workspace's lease of the pool. A lease of another workspace is not found.
func (s *Service) GetLease(ctx context.Context, slug string, poolID uuid.UUID) (Lease, error) {
	tenant, err := s.leaseTenant(ctx, slug)
	if err != nil {
		return Lease{}, err
	}
	lease, err := s.store.GetDedicatedIPLease(ctx, db.GetDedicatedIPLeaseParams{TenantID: tenant.ID, PoolID: poolID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Lease{}, ErrLeaseNotFound
	}
	if err != nil {
		return Lease{}, fmt.Errorf("ippool: read lease: %w", err)
	}
	return Lease{TenantID: lease.TenantID, TenantSlug: tenant.Slug, PoolID: lease.PoolID, Ref: lease.Ref}, nil
}

// ListLeases returns one page of leases in workspace-slug order, page.Limit rows, for
// api.Paginate. The cursor is the workspace slug and the pool ID.
func (s *Service) ListLeases(ctx context.Context, page api.Page) ([]Lease, error) {
	params := db.ListDedicatedIPLeasesParams{Limit: page.Limit()}
	if page.HasCursor() {
		afterPoolID, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterTenantSlug, params.AfterPoolID = true, page.Cursor[0], afterPoolID
	}
	rows, err := s.store.ListDedicatedIPLeases(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("ippool: list leases: %w", err)
	}
	leases := make([]Lease, len(rows))
	for i, row := range rows {
		leases[i] = Lease{TenantID: row.TenantID, TenantSlug: row.TenantSlug, PoolID: row.PoolID, Ref: row.Ref}
	}
	return leases, nil
}

// DeleteLease ends a lease once its pool is draining, before the pool is deleted.
func (s *Service) DeleteLease(ctx context.Context, slug string, poolID uuid.UUID) error {
	tenant, err := s.leaseTenant(ctx, slug)
	if err != nil {
		return err
	}
	lease, err := s.store.GetDedicatedIPLease(ctx, db.GetDedicatedIPLeaseParams{TenantID: tenant.ID, PoolID: poolID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrLeaseNotFound
	}
	if err != nil {
		return fmt.Errorf("ippool: read lease: %w", err)
	}
	_, err = s.store.DeleteDedicatedIPLease(ctx, db.DeleteDedicatedIPLeaseParams{TenantID: lease.TenantID, PoolID: lease.PoolID})
	switch {
	case errors.Is(err, pgx.ErrNoRows), constraintOn(err, constraintDedicatedPoolReferenced):
		return ErrLeaseDeleteConflict
	case err != nil:
		return fmt.Errorf("ippool: delete lease: %w", err)
	}
	return nil
}

// leaseTenant resolves the workspace a lease operation names.
func (s *Service) leaseTenant(ctx context.Context, slug string) (db.Tenant, error) {
	tenant, err := s.store.GetTenantBySlug(ctx, strings.TrimSpace(slug))
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Tenant{}, ErrLeaseNotFound
	}
	if err != nil {
		return db.Tenant{}, fmt.Errorf("ippool: read lease workspace: %w", err)
	}
	return tenant, nil
}
