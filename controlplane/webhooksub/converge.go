// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooksub

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
)

// convergePageSize is how many subscriptions one query of a convergence pass reads.
const convergePageSize = 500

// ErrConsumersUnavailable is a convergence pass without a consumer manager.
var ErrConsumersUnavailable = errors.New("webhooksub: subscription consumers are not configured")

// Convergence summarises one convergence pass over the subscription consumers.
type Convergence struct {
	// Subscriptions is how many subscriptions exist.
	Subscriptions int
	// Ensured is how many consumers the pass created or brought up to date.
	Ensured int
	// Pruned is how many consumers of deleted subscriptions the pass removed.
	Pruned int
	// Failed is how many subscriptions the pass could not converge.
	Failed int
}

// ConvergeConsumers makes the subscription consumers match Postgres: every subscription gets a
// consumer with current settings, and a consumer whose subscription no longer exists is removed.
// A deleted listener's subscriptions are removed by the database, so its consumers go here too.
// The pass reads no request input and returns no subscription data.
//
// It is safe to run on every replica at once. Ensuring an existing consumer keeps its
// acknowledgement floor, and only consumers that existed when the pass began are pruned, after
// Postgres confirms their subscription is gone. A Delete that races the pass at worst leaves a
// consumer for the next pass to remove.
func (s *Service) ConvergeConsumers(ctx context.Context) (Convergence, error) {
	var summary Convergence
	if s.consumers == nil {
		return summary, ErrConsumersUnavailable
	}
	existing, err := s.consumers.SubscriptionConsumers(ctx)
	if err != nil {
		return summary, fmt.Errorf("webhooksub: list subscription consumers: %w", err)
	}
	seen, failures, err := s.ensureAll(ctx, existing, &summary)
	if err != nil {
		return summary, err
	}
	pruned, err := s.pruneConsumers(ctx, existing, seen)
	summary.Pruned = pruned
	if err != nil {
		failures = append(failures, err)
	}
	if len(failures) > 0 {
		return summary, fmt.Errorf("webhooksub: converge subscription consumers: %w", errors.Join(failures...))
	}
	return summary, nil
}

// ensureAll pages through the subscriptions and ensures each one whose consumer is missing or out
// of date. It goes on past a subscription's failure and returns the subscriptions it saw with the
// failures. Its error is a failure to read Postgres or the end of ctx.
func (s *Service) ensureAll(ctx context.Context, existing map[uuid.UUID]bool, summary *Convergence) (map[uuid.UUID]struct{}, []error, error) {
	seen := make(map[uuid.UUID]struct{})
	var failures []error
	after := uuid.Nil()
	for {
		rows, err := s.store.ListWebhookSubscriptionConsumers(ctx, db.ListWebhookSubscriptionConsumersParams{
			AfterID: after, Limit: convergePageSize,
		})
		if err != nil {
			return nil, nil, fmt.Errorf("webhooksub: list subscriptions: %w", err)
		}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return nil, nil, fmt.Errorf("webhooksub: converge subscription consumers: %w", err)
			}
			seen[row.ID] = struct{}{}
			summary.Subscriptions++
			if existing[row.ID] {
				continue
			}
			err := s.consumers.EnsureSubscriptionConsumer(ctx, bus.SubscriptionConsumer{
				ID: row.ID, TenantID: row.TenantID, ListenerID: row.ListenerID, CreatedAt: row.CreatedAt,
			})
			if err != nil {
				summary.Failed++
				failures = append(failures, fmt.Errorf("subscription %s: %w", row.ID, err))
				continue
			}
			summary.Ensured++
		}
		if len(rows) < convergePageSize {
			return seen, failures, nil
		}
		after = rows[len(rows)-1].ID
	}
}

// pruneConsumers removes the consumers, among those that existed when the pass began, whose
// subscription Postgres no longer has. A consumer that cannot be removed does not hold back the
// others; every failure is returned with the count removed.
func (s *Service) pruneConsumers(ctx context.Context, existing map[uuid.UUID]bool, seen map[uuid.UUID]struct{}) (int, error) {
	var candidates []uuid.UUID
	for id := range existing {
		if _, ok := seen[id]; !ok {
			candidates = append(candidates, id)
		}
	}
	if len(candidates) == 0 {
		return 0, nil
	}
	live, err := s.store.ListExistingWebhookSubscriptionIDs(ctx, candidates)
	if err != nil {
		return 0, fmt.Errorf("webhooksub: check subscriptions of consumers: %w", err)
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
		if err := s.consumers.DeleteSubscriptionConsumer(ctx, id); err != nil {
			failures = append(failures, fmt.Errorf("subscription %s: remove consumer of deleted subscription: %w", id, err))
			continue
		}
		pruned++
	}
	return pruned, errors.Join(failures...)
}
