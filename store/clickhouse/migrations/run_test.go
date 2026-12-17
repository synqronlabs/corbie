// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package migrations

import (
	"context"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
)

var (
	migrationFilenamePattern = regexp.MustCompile(`^(\d+)_.*\.sql$`)
	createTablePattern       = regexp.MustCompile(`(?s)CREATE TABLE IF NOT EXISTS (\w+)\n\((.*?)\n\)\n`)
	columnLinePattern        = regexp.MustCompile(`(?m)^    (\w+) `)
)

func TestLatestVersionMatchesHighestEmbeddedMigration(t *testing.T) {
	versions := embeddedMigrationVersions(t)
	require.NotEmpty(t, versions)
	highest := versions[0]
	for _, version := range versions[1:] {
		if version > highest {
			highest = version
		}
	}
	assert.Equal(t, LatestVersion, highest)
}

func TestUpRejectsNilLocker(t *testing.T) {
	err := Up(context.Background(), "clickhouse://localhost:9000", config.ClickHouse{}, nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "locker is nil")
}

func TestBaselineHasTaskAndUsageColumns(t *testing.T) {
	eventColumns := expectedColumns["mail_events"]
	assert.Contains(t, eventColumns, columnSpec{name: "task_originated_at", typeName: "Nullable(DateTime64(3, 'UTC'))"})
	assert.Contains(t, eventColumns, columnSpec{name: "task_class", typeName: "LowCardinality(String)"})
	assert.Contains(t, eventColumns, columnSpec{name: "usage_metric", typeName: "LowCardinality(String)"})
	assert.Contains(t, eventColumns, columnSpec{name: "usage_units", typeName: "UInt64"})
}

// TestMigrationsCreateTheExpectedColumns holds the migrations and the contract
// they are verified against together: a column added to one and not the other is
// a schema that Verify rejects.
func TestMigrationsCreateTheExpectedColumns(t *testing.T) {
	migration, err := fs.ReadFile(FS, "00001_mail_ledger.sql")
	require.NoError(t, err)
	created := createdTableColumns(t, string(migration))
	later, err := fs.ReadFile(FS, "00002_mail_event_trace_id.sql")
	require.NoError(t, err)
	for _, added := range addColumnPattern.FindAllStringSubmatch(upSection(string(later)), -1) {
		created[added[1]] = append(created[added[1]], added[2])
	}
	require.Len(t, created, len(expectedColumns))
	for table, names := range created {
		specs, ok := expectedColumns[table]
		require.True(t, ok, "the migration creates table %q, which the contract does not list", table)
		want := make([]string, 0, len(specs))
		for _, spec := range specs {
			want = append(want, spec.name)
		}
		assert.Equal(t, want, names, "columns of %s", table)
	}
}

// createdTableColumns returns the columns each CREATE TABLE of the baseline
// declares, in the order it declares them.
var addColumnPattern = regexp.MustCompile(`ALTER TABLE (\w+) ADD COLUMN IF NOT EXISTS (\w+)`)

// upSection is the part of a migration that goose applies going up.
func upSection(migration string) string {
	up, _, _ := strings.Cut(migration, "-- +goose Down")
	return up
}

func createdTableColumns(t *testing.T, migration string) map[string][]string {
	t.Helper()
	created := map[string][]string{}
	for _, block := range createTablePattern.FindAllStringSubmatch(migration, -1) {
		columns := make([]string, 0)
		for _, column := range columnLinePattern.FindAllStringSubmatch(block[2], -1) {
			columns = append(columns, column[1])
		}
		created[block[1]] = columns
	}
	return created
}

func TestVerifyRejectsNewerInstalledVersion(t *testing.T) {
	queryRow := func(context.Context, string, ...any) scanRow {
		return scanFunc(func(dest ...any) error {
			*dest[0].(*int64) = LatestVersion + 1
			return nil
		})
	}
	err := verifyWithQuery(context.Background(), "ledger", queryRow)
	require.Error(t, err)
	assert.ErrorContains(t, err, fmt.Sprintf("schema version is %d, require %d", LatestVersion+1, LatestVersion))
}

func TestValidateVersionTableChecksFullShape(t *testing.T) {
	call := 0
	queryRow := func(_ context.Context, _ string, _ ...any) scanRow {
		call++
		switch call {
		case 1:
			return scanFunc(func(dest ...any) error {
				*dest[0].(*string) = "ReplicatedMergeTree"
				*dest[1].(*string) = "date, tstamp, version_id"
				return nil
			})
		case 2:
			return scanFunc(func(dest ...any) error {
				*dest[0].(*uint64) = 4
				*dest[1].(*uint64) = 4
				return nil
			})
		default:
			return scanFunc(func(...any) error { return fmt.Errorf("unexpected query") })
		}
	}

	require.NoError(t, validateVersionTable(context.Background(), "ledger", queryRow))
	assert.Equal(t, 2, call)
}

func embeddedMigrationVersions(t *testing.T) []int64 {
	t.Helper()
	entries, err := fs.ReadDir(FS, ".")
	require.NoError(t, err)
	versions := make([]int64, 0, len(entries))
	for _, entry := range entries {
		matches := migrationFilenamePattern.FindStringSubmatch(entry.Name())
		if len(matches) == 0 {
			continue
		}
		version, err := strconv.ParseInt(matches[1], 10, 64)
		require.NoError(t, err)
		versions = append(versions, version)
	}
	return versions
}

type scanFunc func(...any) error

func (f scanFunc) Scan(dest ...any) error {
	return f(dest...)
}
