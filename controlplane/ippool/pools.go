// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

// The pool constraints the resource tells apart.
const (
	constraintPoolName                 = "ip_pools_name_key"
	constraintDedicatedPoolReferenced  = "dedicated_ip_pool_referenced"
	constraintActiveIPPoolNeedsAddress = "ip_pool_active_ip_required"
	constraintActiveAddressCheck       = "ip_addresses_active_check"
)

// CreatePool adds a pool in provisioning. The scheduler activates it once its stream and consumer
// exist and it holds an active address (core/docs/design/delivery.md, "Pools and queues").
func (s *Service) CreatePool(ctx context.Context, in PoolInput) (db.IpPool, error) {
	normalized, err := validatePool(in, false)
	if err != nil {
		return db.IpPool{}, err
	}
	steps, err := encodeWarmupSteps(normalized.WarmupSteps)
	if err != nil {
		return db.IpPool{}, err
	}
	pool, err := s.store.CreateIPPool(ctx, db.CreateIPPoolParams{
		Name: normalized.Name, StreamType: normalized.StreamType, Weight: *normalized.Weight, WarmupSteps: steps,
	})
	if uniqueOn(err, constraintPoolName) {
		return db.IpPool{}, ErrPoolNameTaken
	}
	if err != nil {
		return db.IpPool{}, fmt.Errorf("ippool: create pool: %w", err)
	}
	return pool, nil
}

// ListAgents returns one page of edge agents in name order, page.Limit rows, for api.Paginate.
func (s *Service) ListAgents(ctx context.Context, page api.Page) ([]db.EdgeAgent, error) {
	params := db.ListEdgeAgentsParams{Limit: page.Limit()}
	if page.HasCursor() {
		afterID, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterName, params.AfterID = true, page.Cursor[0], afterID
	}
	agents, err := s.store.ListEdgeAgents(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("ippool: list edge agents: %w", err)
	}
	return agents, nil
}

// GetPool returns a pool by ID.
func (s *Service) GetPool(ctx context.Context, id uuid.UUID) (db.IpPool, error) {
	pool, err := s.store.GetIPPool(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.IpPool{}, ErrPoolNotFound
	}
	if err != nil {
		return db.IpPool{}, fmt.Errorf("ippool: read pool: %w", err)
	}
	return pool, nil
}

// ListPools returns one page of pools in name order, page.Limit rows, for api.Paginate. The cursor
// is the pool's name and ID.
func (s *Service) ListPools(ctx context.Context, page api.Page) ([]db.IpPool, error) {
	params := db.ListIPPoolsParams{Limit: page.Limit()}
	if page.HasCursor() {
		afterID, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterName, params.AfterID = true, page.Cursor[0], afterID
	}
	pools, err := s.store.ListIPPools(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("ippool: list pools: %w", err)
	}
	return pools, nil
}

// ReconcilePool moves a pool to the declared state, creating it when it does not exist yet and the
// declared state is provisioning. The query is the authority on the transitions it allows and
// refuses a stream-type change on a pool with addresses or a lease. A change to the weight or the
// warmup steps reaches the agents with the next configuration sweep.
func (s *Service) ReconcilePool(ctx context.Context, id uuid.UUID, in PoolInput) (db.IpPool, error) {
	normalized, err := validatePool(in, true)
	if err != nil {
		return db.IpPool{}, err
	}
	steps, err := encodeWarmupSteps(normalized.WarmupSteps)
	if err != nil {
		return db.IpPool{}, err
	}
	updated, err := s.store.ReconcileIPPool(ctx, db.ReconcileIPPoolParams{
		ID: id, Name: normalized.Name, StreamType: normalized.StreamType,
		Status: normalized.Status, Weight: *normalized.Weight, WarmupSteps: steps,
	})
	switch {
	case uniqueOn(err, constraintPoolName):
		return db.IpPool{}, ErrPoolNameTaken
	case errors.Is(err, pgx.ErrNoRows), constraintOn(err, constraintDedicatedPoolReferenced):
		return db.IpPool{}, ErrPoolTransition
	case err != nil:
		return db.IpPool{}, fmt.Errorf("ippool: reconcile pool: %w", err)
	}
	return updated, nil
}

// DeletePool removes a drained pool that holds no address and no lease.
func (s *Service) DeletePool(ctx context.Context, id uuid.UUID) error {
	if _, err := s.GetPool(ctx, id); err != nil {
		return err
	}
	if _, err := s.store.DeleteIPPool(ctx, id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPoolDeleteConflict
		}
		return fmt.Errorf("ippool: delete pool: %w", err)
	}
	return nil
}

// Dedicated reports whether a workspace leases the pool: a pool is dedicated exactly when it has a
// lease, so the answer follows the lease and is never configured.
func (s *Service) Dedicated(ctx context.Context, id uuid.UUID) (bool, error) {
	leases, err := s.store.ListDedicatedIPLeasesByPool(ctx, id)
	if err != nil {
		return false, fmt.Errorf("ippool: read pool leases: %w", err)
	}
	return len(leases) > 0, nil
}
