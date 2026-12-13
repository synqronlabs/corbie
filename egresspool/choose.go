// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package egresspool

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	db "corbie.sh/store/postgres/gen"
)

// ErrLeasedPoolsUnavailable is returned when a workspace leases pools for the stream type but none
// of them can send now. The workspace's mail never leaves its leased IPs, so the accept path
// refuses the message with a temporary failure and the sender retries.
var ErrLeasedPoolsUnavailable = errors.New("leased ip pools unavailable")

// Pools reads the pools a task may go to. *db.Queries implements it; the accept path wraps it in
// its cache.
type Pools interface {
	ListLeasedIPPoolsForStreamType(ctx context.Context, arg db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error)
	ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error)
}

// Choose returns the pool for one outbound task at acceptance, spreading recipients across the
// eligible pools by effective weight (core/docs/design/delivery.md, "Accepting a message"). A workspace that
// leases pools for the stream type sends only from them; any other workspace sends from the shared
// pools. Only an active pool with at least one active IP is eligible.
func Choose(ctx context.Context, pools Pools, tenantID uuid.UUID, streamType, recipient string) (db.IpPool, error) {
	normalized, err := normalizeStreamType(streamType)
	if err != nil {
		return db.IpPool{}, err
	}
	leased, err := pools.ListLeasedIPPoolsForStreamType(ctx, db.ListLeasedIPPoolsForStreamTypeParams{
		TenantID:   tenantID,
		StreamType: normalized,
	})
	if err != nil {
		return db.IpPool{}, fmt.Errorf("list leased ip pools: %w", err)
	}
	if len(leased) > 0 {
		return chooseLeased(recipient, normalized, leased)
	}
	return ChooseShared(ctx, pools, normalized, recipient)
}

// ChooseShared returns a shared pool for one outbound task, whatever the workspace leases. It
// serves corbie.deliver:shared(), the routing script's explicit request for the shared pools.
func ChooseShared(ctx context.Context, pools Pools, streamType, recipient string) (db.IpPool, error) {
	normalized, err := normalizeStreamType(streamType)
	if err != nil {
		return db.IpPool{}, err
	}
	shared, err := pools.ListIPPoolsByStreamType(ctx, normalized)
	if err != nil {
		return db.IpPool{}, fmt.Errorf("list shared ip pools: %w", err)
	}
	return SelectIPPool(recipient, normalized, shared)
}

func chooseLeased(recipient, streamType string, leased []db.ListLeasedIPPoolsForStreamTypeRow) (db.IpPool, error) {
	eligible := make([]Candidate, 0, len(leased))
	for _, row := range leased {
		if row.Eligible {
			eligible = append(eligible, Candidate{IpPool: row.IpPool, EffectiveWeight: row.EffectiveWeight})
		}
	}
	pool, err := SelectIPPool(recipient, streamType, eligible)
	if errors.Is(err, ErrNoEligibleIPPools) {
		return db.IpPool{}, fmt.Errorf("%w for stream type %q", ErrLeasedPoolsUnavailable, streamType)
	}
	return pool, err
}
