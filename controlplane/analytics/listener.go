// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	db "corbie.sh/store/postgres/gen"
)

// ResourceState is how analytics names a resource a key refers to: not a resource at all, a current
// one, or one the workspace no longer has.
type ResourceState int

const (
	// ResourceNotApplicable is a dimension value that does not name a resource.
	ResourceNotApplicable ResourceState = iota
	// ResourceCurrent is a resource the workspace still has.
	ResourceCurrent
	// ResourceDeletedOrUnknown is a resource the workspace no longer has, or never had.
	ResourceDeletedOrUnknown
)

// The display name analytics uses for a listener the workspace no longer has.
const deletedListenerName = "Deleted or unknown listener"

// ListenerIdentity is one listener as analytics names it.
type ListenerIdentity struct {
	ListenerID  uuid.UUID
	DisplayName string
	State       ResourceState
}

// ListenerEntry is one ranked listener and its created task count.
type ListenerEntry struct {
	ListenerIdentity
	Tasks int64
}

// ListenerBreakdown is the bounded listener ranking and the workspace's complete task total.
type ListenerBreakdown struct {
	Limit      int32
	TotalTasks int64
	Items      []ListenerEntry
	OtherTasks int64
}

// resolveListener names a listener, reporting a deleted or unknown one without failing the request.
// The lookup is scoped to the workspace: another workspace's listener is unknown here.
func (s *Service) resolveListener(ctx context.Context, tenantID, listenerID uuid.UUID) (ListenerIdentity, error) {
	identity := ListenerIdentity{
		ListenerID: listenerID, DisplayName: deletedListenerName, State: ResourceDeletedOrUnknown,
	}
	row, err := s.listeners.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: listenerID, TenantID: tenantID})
	switch {
	case err == nil:
		identity.DisplayName = row.DisplayName
		identity.State = ResourceCurrent
	case errors.Is(err, pgx.ErrNoRows):
	default:
		return ListenerIdentity{}, fmt.Errorf("load listener %s for analytics: %w", listenerID, err)
	}
	return identity, nil
}

// listenerBreakdown ranks the query's listeners, resolves their names, and computes the tasks the
// ranking omits. A ranking that is longer than the limit, repeats a listener, or exceeds the
// workspace total is a representation failure.
func (s *Service) listenerBreakdown(ctx context.Context, tenantID uuid.UUID, ranking ListenerRanking) (ListenerBreakdown, error) {
	if len(ranking.Items) > listenerLimit {
		return ListenerBreakdown{}, fmt.Errorf("%w: the listener ranking exceeds its result limit", ErrRepresentation)
	}
	items := make([]ListenerEntry, len(ranking.Items))
	seen := make(map[uuid.UUID]struct{}, len(ranking.Items))
	var ranked int64
	for i, item := range ranking.Items {
		if _, exists := seen[item.ListenerID]; exists {
			return ListenerBreakdown{}, fmt.Errorf("%w: the listener ranking contains a duplicate listener", ErrRepresentation)
		}
		seen[item.ListenerID] = struct{}{}
		summed, err := addCounts(ranked, item.Tasks)
		if err != nil {
			return ListenerBreakdown{}, err
		}
		ranked = summed
		identity, err := s.resolveListener(ctx, tenantID, item.ListenerID)
		if err != nil {
			return ListenerBreakdown{}, s.listenerLookupFailed(ctx, tenantID, err)
		}
		items[i] = ListenerEntry{ListenerIdentity: identity, Tasks: item.Tasks}
	}
	if ranking.TotalTasks < ranked {
		return ListenerBreakdown{}, fmt.Errorf("%w: the listener total is less than the ranked task counts", ErrRepresentation)
	}
	return ListenerBreakdown{
		Limit: listenerLimit, TotalTasks: ranking.TotalTasks, Items: items,
		OtherTasks: ranking.TotalTasks - ranked,
	}, nil
}
