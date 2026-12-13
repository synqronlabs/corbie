// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tenant

import (
	"context"
	"fmt"

	"uuid"

	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
)

// OperatorOwner is the owner of the holds the hold API sets and releases. Every other actor holds a
// workspace with an owner token of its own, so the operator never releases another actor's hold.
const OperatorOwner = "operator"

// HoldChange names one owner's hold on a workspace. Reason is used only when setting it.
type HoldChange struct {
	Slug   string
	Scope  string
	Owner  string
	Reason string
	// Actor is who made the change, as the hold history records it.
	Actor string
}

// Holds returns every owner's hold on the workspace slug names.
func (s *Service) Holds(ctx context.Context, slug string) ([]db.TenantHold, error) {
	t, err := lookup(ctx, s.store, slug)
	if err != nil {
		return nil, err
	}
	holds, err := s.store.ListTenantHolds(ctx, t.ID)
	if err != nil {
		return nil, fmt.Errorf("tenant: list holds: %w", err)
	}
	return holds, nil
}

// SetHold sets the owner's hold on the workspace in the scope, or replaces its reason, and records
// the change. Another owner's hold is not touched. The edge agents are told after it commits; when
// that fails the change stands and ErrHoldNotPublished asks the caller to repeat it, which is safe.
func (s *Service) SetHold(ctx context.Context, change HoldChange) (db.TenantHold, error) {
	t, err := lookup(ctx, s.store, change.Slug)
	if err != nil {
		return db.TenantHold{}, err
	}
	var hold db.TenantHold
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		hold, err = q.UpsertTenantHold(ctx, db.UpsertTenantHoldParams{
			TenantID: t.ID, Scope: change.Scope, Owner: change.Owner, Reason: change.Reason, SetBy: change.Actor,
		})
		if err != nil {
			return fmt.Errorf("tenant: set hold: %w", err)
		}
		return recordHold(ctx, q, hold, "set", change.Actor)
	})
	if err != nil {
		return db.TenantHold{}, err
	}
	if err := s.publish(ctx, t.ID); err != nil {
		return db.TenantHold{}, err
	}
	return hold, nil
}

// ReleaseHold releases the owner's hold on the workspace in the scope, if it has one, and tells the
// edge agents either way, so repeating a release that was not published publishes it.
func (s *Service) ReleaseHold(ctx context.Context, change HoldChange) error {
	t, err := lookup(ctx, s.store, change.Slug)
	if err != nil {
		return err
	}
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		released, err := q.DeleteTenantHold(ctx, db.DeleteTenantHoldParams{TenantID: t.ID, Scope: change.Scope, Owner: change.Owner})
		if err != nil {
			return fmt.Errorf("tenant: release hold: %w", err)
		}
		for _, hold := range released {
			if err := recordHold(ctx, q, hold, "released", change.Actor); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return s.publish(ctx, t.ID)
}

// recordHold appends a hold change to the workspace's hold history.
func recordHold(ctx context.Context, q db.Querier, hold db.TenantHold, action, actor string) error {
	reason := hold.Reason
	if err := q.InsertTenantHoldEvent(ctx, db.InsertTenantHoldEventParams{
		TenantID: hold.TenantID, Scope: hold.Scope, Owner: hold.Owner, Action: action, Reason: &reason, Actor: actor,
	}); err != nil {
		return fmt.Errorf("tenant: record hold %s: %w", action, err)
	}
	return nil
}

// publish writes the workspace's effective holds, read after the change committed, to the bucket
// edge agents watch: the entry while any scope is held, and none once nothing is.
func (s *Service) publish(ctx context.Context, tenantID uuid.UUID) error {
	held, err := s.Held(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrHoldNotPublished, err)
	}
	key := bus.HoldKey(tenantID)
	if !held.Access && !held.Outbound {
		if err := s.bucket.Delete(ctx, key); err != nil {
			return fmt.Errorf("%w: %w", ErrHoldNotPublished, err)
		}
		return nil
	}
	value, err := proto.Marshal(&events.TenantHolds{Access: held.Access, Outbound: held.Outbound, UpdatedAtUnixMs: s.now().UnixMilli()})
	if err != nil {
		return fmt.Errorf("%w: encode: %w", ErrHoldNotPublished, err)
	}
	if _, err := s.bucket.Put(ctx, key, value); err != nil {
		return fmt.Errorf("%w: %w", ErrHoldNotPublished, err)
	}
	return nil
}
