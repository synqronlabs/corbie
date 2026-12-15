// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package listener

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	db "corbie.sh/store/postgres/gen"
)

// restorePageSize is how many listeners one query of the restore reads.
const restorePageSize = 500

// RestoreNotificationConsumers ensures the notification consumer of every listener whose setting
// is enabled, across workspaces, and reports how many it ensured. The setting is the record of
// truth and the consumer follows it, so this repairs a consumer the client tier lost with its
// store, or one an earlier version created on a server no client reads. Ensuring an existing
// consumer leaves it and its acknowledgement floor in place, so the restore is safe on every start
// and from every replica.
//
// It reads no request input and returns no listener data; it only converges consumers that the
// listeners' own settings already grant.
func (s *Service) RestoreNotificationConsumers(ctx context.Context) (int, error) {
	if s.notifications == nil {
		return 0, ErrNotificationsUnavailable
	}
	var r restoreRun
	after := uuid.Nil()
	for {
		rows, err := s.store.ListNotificationListeners(ctx, db.ListNotificationListenersParams{
			AfterID: after, Limit: restorePageSize,
		})
		if err != nil {
			return r.ensured, fmt.Errorf("listener: list listeners with notifications enabled: %w", err)
		}
		if err := s.ensureConsumers(ctx, rows, &r); err != nil {
			return r.ensured, err
		}
		if len(rows) < restorePageSize {
			return r.ensured, r.err()
		}
		after = rows[len(rows)-1].ID
	}
}

// restoreRun tallies one restore across its pages, so a failed listener on one page never holds
// back the listeners on later ones.
type restoreRun struct {
	ensured, failed int
	first           error
}

func (r *restoreRun) fail(listenerID uuid.UUID, err error) {
	if r.first == nil {
		r.first = fmt.Errorf("listener %s: %w", listenerID, err)
	}
	r.failed++
}

func (r *restoreRun) err() error {
	if r.first == nil {
		return nil
	}
	return fmt.Errorf("listener: restore notification consumers: %d failed, first: %w", r.failed, r.first)
}

// ensureConsumers ensures each row's consumer and records the outcome in r. It goes on past a
// listener's failure, so one listener cannot hold back the rest, and stops only when ctx ends.
func (s *Service) ensureConsumers(ctx context.Context, rows []db.ListNotificationListenersRow, r *restoreRun) error {
	for _, row := range rows {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("listener: restore notification consumers: %w", err)
		}
		live, err := s.ensureConsumer(ctx, row)
		if err != nil {
			r.fail(row.ID, err)
			continue
		}
		if live {
			r.ensured++
		}
	}
	return nil
}

// ensureConsumer ensures one listener's consumer, then checks that the listener still exists. The
// page was read before the ensure, so a Delete can remove the row and its consumer in between;
// Delete removes the consumer only after the row, so once the row is seen gone here, removing the
// consumer again leaves no orphan whichever order the two ran in. A listener whose notifications
// were switched off meanwhile keeps its consumer, and with it its acknowledgement floor. It reports
// whether the listener still exists.
func (s *Service) ensureConsumer(ctx context.Context, row db.ListNotificationListenersRow) (bool, error) {
	if err := s.notifications.EnsureListenerConsumer(ctx, row.TenantID, row.ID); err != nil {
		return false, err
	}
	_, err := s.store.GetListenerByTenant(ctx, db.GetListenerByTenantParams(row))
	if errors.Is(err, pgx.ErrNoRows) {
		if err := s.notifications.DeleteListenerConsumer(ctx, row.ID); err != nil {
			return false, fmt.Errorf("remove consumer of deleted listener: %w", err)
		}
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("recheck listener: %w", err)
	}
	return true, nil
}
