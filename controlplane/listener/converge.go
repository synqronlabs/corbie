// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package listener

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	db "corbie.sh/store/postgres/gen"
)

// convergePageSize is how many enabled listeners one query of a convergence pass reads.
const convergePageSize = 500

// Convergence summarises one convergence pass over the notification consumers.
type Convergence struct {
	// Enabled is how many listeners have notifications enabled.
	Enabled int
	// Ensured is how many consumers the pass created or brought up to date.
	Ensured int
	// Pruned is how many consumers of deleted listeners the pass removed.
	Pruned int
	// Failed is how many listeners the pass could not converge.
	Failed int
}

// ConvergeNotificationConsumers makes the notification consumers match Postgres. Every listener
// with notifications enabled gets a consumer with current settings, and a consumer whose listener
// no longer exists is removed. A listener whose notifications are disabled keeps its consumer, and
// with it its acknowledgement floor. The pass reads no request input and returns no listener data.
//
// It is safe to run on every replica at once. Ensuring an existing consumer keeps its
// acknowledgement floor, and only consumers that existed when the pass began are pruned, after
// Postgres confirms their listener is gone. A Delete that races the pass at worst leaves a consumer
// for the next pass to remove.
func (s *Service) ConvergeNotificationConsumers(ctx context.Context) (Convergence, error) {
	var summary Convergence
	if s.notifications == nil {
		return summary, ErrNotificationsUnavailable
	}
	existing, err := s.notifications.ListenerConsumers(ctx)
	if err != nil {
		return summary, fmt.Errorf("listener: list notification consumers: %w", err)
	}
	enabled, failures, err := s.ensureEnabled(ctx, existing, &summary)
	if err != nil {
		return summary, err
	}
	pruned, err := s.pruneConsumers(ctx, existing, enabled)
	summary.Pruned = pruned
	if err != nil {
		failures = append(failures, err)
	}
	if len(failures) > 0 {
		return summary, fmt.Errorf("listener: converge notification consumers: %w", errors.Join(failures...))
	}
	return summary, nil
}

// ensureEnabled pages through the enabled listeners and ensures each one whose consumer is missing
// or out of date. It goes on past a listener's failure, so one listener cannot hold back the rest,
// and returns the enabled listeners with the failures. Its error is a failure to read Postgres or
// the end of ctx.
func (s *Service) ensureEnabled(ctx context.Context, existing map[uuid.UUID]bool, summary *Convergence) (map[uuid.UUID]struct{}, []error, error) {
	enabled := make(map[uuid.UUID]struct{})
	var failures []error
	after := uuid.Nil()
	for {
		rows, err := s.store.ListNotificationListeners(ctx, db.ListNotificationListenersParams{
			AfterID: after, Limit: convergePageSize,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("listener: list listeners with notifications enabled: %w", err)
		}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return nil, nil, fmt.Errorf("listener: converge notification consumers: %w", err)
			}
			enabled[row.ID] = struct{}{}
			summary.Enabled++
			if existing[row.ID] {
				continue
			}
			if err := s.notifications.EnsureListenerConsumer(ctx, row.TenantID, row.ID); err != nil {
				summary.Failed++
				failures = append(failures, fmt.Errorf("listener %s: %w", row.ID, err))
				continue
			}
			summary.Ensured++
		}
		if len(rows) < convergePageSize {
			return enabled, failures, nil
		}
		after = rows[len(rows)-1].ID
	}
}

// pruneConsumers removes the consumers, among those that existed when the pass began, whose
// listener Postgres no longer has. Consumers of enabled listeners are skipped without a query; the
// rest are checked, since a disabled listener keeps its consumer. A consumer that cannot be removed
// does not hold back the others; every failure is returned with the count removed.
func (s *Service) pruneConsumers(ctx context.Context, existing map[uuid.UUID]bool, enabled map[uuid.UUID]struct{}) (int, error) {
	var candidates []uuid.UUID
	for id := range existing {
		if _, ok := enabled[id]; !ok {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	live, err := s.store.ListExistingListenerIDs(ctx, candidates)
	if err != nil {
		return 0, fmt.Errorf("listener: check listeners of notification consumers: %w", err)
	}
	kept := make(map[uuid.UUID]struct{}, len(live))
	for _, id := range live {
		kept[id] = struct{}{}
	}
	pruned := 0
	var failures []error
	for _, id := range candidates {
		if _, ok := kept[id]; ok {
			continue
		}
		if err := ctx.Err(); err != nil {
			return pruned, errors.Join(append(failures, err)...)
		}
		if err := s.notifications.DeleteListenerConsumer(ctx, id); err != nil {
			failures = append(failures, fmt.Errorf("listener %s: remove consumer of deleted listener: %w", id, err))
			continue
		}
		pruned++
	}
	return pruned, errors.Join(failures...)
}
