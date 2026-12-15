// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package listener

import (
	"context"
	"fmt"

	"uuid"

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
	ensured := 0
	after := uuid.Nil()
	for {
		rows, err := s.store.ListNotificationListeners(ctx, db.ListNotificationListenersParams{
			AfterID: after, Limit: restorePageSize,
		})
		if err != nil {
			return ensured, fmt.Errorf("listener: list listeners with notifications enabled: %w", err)
		}
		page, err := s.ensureConsumers(ctx, rows)
		ensured += page
		if err != nil {
			return ensured, err
		}
		if len(rows) < restorePageSize {
			return ensured, nil
		}
		after = rows[len(rows)-1].ID
	}
}

// ensureConsumers ensures each row's consumer. It goes on past a failure, so one listener cannot
// hold back the rest, and reports how many failed with the first error.
func (s *Service) ensureConsumers(ctx context.Context, rows []db.ListNotificationListenersRow) (int, error) {
	ensured, failed := 0, 0
	var first error
	for _, row := range rows {
		if err := s.notifications.EnsureListenerConsumer(ctx, row.TenantID, row.ID); err != nil {
			if first == nil {
				first = fmt.Errorf("listener %s: %w", row.ID, err)
			}
			failed++
			continue
		}
		ensured++
	}
	if first != nil {
		return ensured, fmt.Errorf("listener: restore notification consumers: %d failed, first: %w", failed, first)
	}
	return ensured, nil
}
