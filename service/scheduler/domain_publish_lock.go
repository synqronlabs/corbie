// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	db "corbie.sh/store/postgres/gen"
)

// domainPublishReader reads a domain and holds it while its keys and records are written.
type domainPublishReader interface {
	GetDomainForPublish(ctx context.Context, id uuid.UUID) (db.Domain, error)
}

// withDomainPublishLock runs publish for a sending domain while the domain is held FOR SHARE, so
// switching its sending off waits until the DKIM keys and platform records are written, and the
// removal it queues runs after them. A domain that no longer exists or no longer sends is skipped.
// publish gets the querier of the transaction that holds the domain; a write to the domain's row
// must go through it. Without a transaction runner the domain is read without being held.
func withDomainPublishLock[Q domainPublishReader](ctx context.Context, tx QueryTxRunner, queries Q, id uuid.UUID, publish func(Q, db.Domain) error) error {
	run := func(q Q) error {
		domain, err := q.GetDomainForPublish(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("load domain: %w", err)
		}
		if !domain.SendingEnabled {
			return nil
		}
		return publish(q, domain)
	}
	if tx == nil {
		return run(queries)
	}
	return tx.RunInTx(ctx, func(q db.Querier) error {
		held, ok := any(q).(Q)
		if !ok {
			return fmt.Errorf("transaction querier %T cannot publish a domain", q)
		}
		return run(held)
	})
}
