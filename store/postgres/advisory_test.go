// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package postgres

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"
)

func TestAdvisoryLockerRejectsMissingDependencies(t *testing.T) {
	ctx := context.Background()

	err := NewAdvisoryLocker(nil, "corbie/clickhouse-migrations/test").Lock(ctx, nil)
	require.ErrorContains(t, err, "has no pool")

	err = NewAdvisoryLocker(new(pgxpool.Pool), " ").Lock(ctx, nil)
	require.ErrorContains(t, err, "key is empty")

	unheld := NewAdvisoryLocker(new(pgxpool.Pool), "corbie/clickhouse-migrations/test")
	err = unheld.Unlock(ctx, nil)
	require.ErrorContains(t, err, "is not held")
}
