// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveClickHouseDefaultsDatabase(t *testing.T) {
	resolved, err := ResolveClickHouse(ClickHouse{Database: " "})

	require.NoError(t, err)
	assert.Equal(t, DefaultClickHouseDatabase, resolved.Database)
}

func TestResolveClickHouseNormalizesTLSCAFile(t *testing.T) {
	resolved, err := ResolveClickHouse(ClickHouse{
		DSN:       "clickhouse://user:pass@clickhouse.corbie-production.svc.cluster.local:9440?secure=true",
		TLSCAFile: "  /etc/clickhouse/ca.crt  ",
	})

	require.NoError(t, err)
	assert.Equal(t, "/etc/clickhouse/ca.crt", resolved.TLSCAFile)

	unset, err := ResolveClickHouse(ClickHouse{})
	require.NoError(t, err)
	assert.Empty(t, unset.TLSCAFile)
}
