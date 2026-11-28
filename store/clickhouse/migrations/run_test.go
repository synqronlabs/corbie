package migrations

import (
	"context"
	"fmt"
	"io/fs"
	"regexp"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
)

var migrationFilenamePattern = regexp.MustCompile(`^(\d+)_.*\.sql$`)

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

func TestVersionTwoAddsTaskAnalyticsColumns(t *testing.T) {
	eventColumns := expectedColumnsV2["mail_events"]
	assert.Contains(t, eventColumns, columnSpec{name: "task_originated_at", typeName: "Nullable(DateTime64(3, 'UTC'))"})
	assert.Contains(t, eventColumns, columnSpec{name: "task_class", typeName: "LowCardinality(String)"})
}

func TestEveryEmbeddedMigrationHasSchemaValidator(t *testing.T) {
	for _, version := range embeddedMigrationVersions(t) {
		assert.Contains(t, schemaValidators, version)
	}
}

func TestValidatePreMigrationSchemaAllowsCompatiblePartialFreshInstall(t *testing.T) {
	for _, tc := range []struct {
		name                string
		objectCount         uint64
		matchingObjectCount uint64
		eventColumnCount    uint64
		hashColumnCount     uint64
		matchingColumnCount uint64
		wantErr             bool
	}{
		{name: "empty"},
		{
			name:                "compatible partial table",
			objectCount:         1,
			matchingObjectCount: 1,
			eventColumnCount:    uint64(len(expectedColumnsV1["mail_events"])),
			matchingColumnCount: uint64(len(expectedColumnsV1["mail_events"])),
		},
		{
			name:                "all objects before version record",
			objectCount:         5,
			matchingObjectCount: 5,
			eventColumnCount:    uint64(len(expectedColumnsV1["mail_events"])),
			hashColumnCount:     uint64(len(expectedColumnsV1["mail_event_hashes"])),
			matchingColumnCount: uint64(len(expectedColumnsV1["mail_events"]) + len(expectedColumnsV1["mail_event_hashes"])),
		},
		{name: "incompatible object", objectCount: 1, wantErr: true},
		{
			name:                "incompatible partial table columns",
			objectCount:         1,
			matchingObjectCount: 1,
			eventColumnCount:    uint64(len(expectedColumnsV1["mail_events"]) - 1),
			matchingColumnCount: uint64(len(expectedColumnsV1["mail_events"]) - 1),
			wantErr:             true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := 0
			queryRow := func(_ context.Context, _ string, _ ...any) scanRow {
				call++
				switch call {
				case 1:
					return scanFunc(func(dest ...any) error {
						*dest[0].(*uint64) = tc.objectCount
						*dest[1].(*uint64) = tc.matchingObjectCount
						return nil
					})
				case 2:
					return scanFunc(func(dest ...any) error {
						*dest[0].(*uint64) = tc.eventColumnCount
						*dest[1].(*uint64) = tc.hashColumnCount
						*dest[2].(*uint64) = tc.matchingColumnCount
						return nil
					})
				default:
					return scanFunc(func(...any) error { return fmt.Errorf("unexpected query") })
				}
			}

			err := validatePreMigrationSchema(context.Background(), "mxraven", 0, 1, nil, queryRow)
			if tc.wantErr {
				require.Error(t, err)
				assert.ErrorContains(t, err, "incompatible with version 1")
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestValidatePreMigrationSchemaUsesInstalledVersionValidator(t *testing.T) {
	calledVersion := int64(0)
	validators := map[int64]schemaValidator{
		1: func(context.Context, string, queryRowFunc) error {
			calledVersion = 1
			return nil
		},
		2: func(context.Context, string, queryRowFunc) error {
			calledVersion = 2
			return nil
		},
	}

	err := validatePreMigrationSchema(context.Background(), "mxraven", 1, 2, validators, nil)
	require.NoError(t, err)
	assert.Equal(t, int64(1), calledVersion)
}

func TestValidatePreMigrationSchemaRejectsNewerInstalledVersion(t *testing.T) {
	err := validatePreMigrationSchema(context.Background(), "mxraven", 2, 1, schemaValidators, nil)
	require.Error(t, err)
	assert.ErrorContains(t, err, "newer than supported version 1")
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

	require.NoError(t, validateVersionTable(context.Background(), "mxraven", queryRow))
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
