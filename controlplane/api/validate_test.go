// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSearchPattern(t *testing.T) {
	t.Run("normalizes and escapes literal wildcard characters", func(t *testing.T) {
		pattern, err := SearchPattern(` Mixed%_Value\Path `)
		require.NoError(t, err)
		require.NotNil(t, pattern)
		assert.Equal(t, `%mixed\%\_value\\path%`, *pattern)
	})
	t.Run("ignores blank values", func(t *testing.T) {
		pattern, err := SearchPattern("  ")
		require.NoError(t, err)
		assert.Nil(t, pattern)
	})
	t.Run("rejects values shorter than three characters", func(t *testing.T) {
		_, err := SearchPattern("ab")
		require.EqualError(t, err, "q must be between 3 and 200 characters")
		assert.ErrorIs(t, err, ErrInvalidRequest)
	})
	t.Run("counts Unicode characters rather than bytes", func(t *testing.T) {
		pattern, err := SearchPattern("郵件網")
		require.NoError(t, err)
		require.NotNil(t, pattern)
		assert.Equal(t, "%郵件網%", *pattern)
	})
	t.Run("rejects values longer than two hundred characters", func(t *testing.T) {
		_, err := SearchPattern(strings.Repeat("a", 201))
		assert.EqualError(t, err, "q must be between 3 and 200 characters")
	})
}

func TestTimeRange(t *testing.T) {
	from := time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC)
	to := from.Add(time.Hour)
	require.NoError(t, TimeRange("added_from", &from, "added_to", &to))
	require.NoError(t, TimeRange("added_from", &from, "added_to", nil))
	require.EqualError(t, TimeRange("added_from", &to, "added_to", &from), "added_from must be before added_to")
	assert.EqualError(t, TimeRange("added_from", &from, "added_to", &from), "added_from must be before added_to")
}

func TestOptionalText(t *testing.T) {
	value, err := OptionalText("actor_id", "  worker-1 ", 200)
	require.NoError(t, err)
	assert.Equal(t, "worker-1", *value)

	value, err = OptionalText("actor_id", " ", 200)
	require.NoError(t, err)
	assert.Nil(t, value)

	_, err = OptionalText("actor_id", strings.Repeat("é", 201), 200)
	assert.EqualError(t, err, "actor_id must not exceed 200 characters")
}

func TestDisplayName(t *testing.T) {
	name, err := DisplayName("  Delivery alerts  ")
	require.NoError(t, err)
	assert.Equal(t, "Delivery alerts", name)

	_, err = DisplayName(" ")
	var invalid *ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Equal(t, "/display_name", invalid.Fields[0].Pointer)

	_, err = DisplayName(strings.Repeat("ü", 255))
	require.NoError(t, err, "the limit counts characters, not bytes")
	_, err = DisplayName(strings.Repeat("a", 256))
	assert.EqualError(t, err, "display_name must be 255 characters or fewer: display_name must be 255 characters or fewer")
}

func TestResourceRef(t *testing.T) {
	ref, err := ResourceRef("set_ref", " vip.list_1-a ")
	require.NoError(t, err)
	assert.Equal(t, "vip.list_1-a", ref)

	for _, bad := range []string{"", " ", "-starts-with-hyphen", "has space", "slash/inside", strings.Repeat("a", 101)} {
		_, err := ResourceRef("set_ref", bad)
		require.Error(t, err, "%q", bad)
	}
	_, err = ResourceRef("set_ref", strings.Repeat("a", 100))
	require.NoError(t, err)
}

func TestIsUniqueViolation(t *testing.T) {
	assert.True(t, IsUniqueViolation(fmt.Errorf("insert: %w", &pgconn.PgError{Code: "23505"})))
	assert.False(t, IsUniqueViolation(&pgconn.PgError{Code: "23503"}), "a foreign key violation is not a uniqueness conflict")
	assert.False(t, IsUniqueViolation(errors.New("23505")))
}

func TestPostgresValues(t *testing.T) {
	assert.Nil(t, TimePtr(pgtype.Timestamptz{}))
	local := time.Date(2026, 7, 1, 12, 0, 0, 0, time.FixedZone("offset", 2*60*60))
	assert.Equal(t, local.UTC(), *TimePtr(pgtype.Timestamptz{Time: local, Valid: true}))
	assert.Equal(t, time.UTC, TimePtr(pgtype.Timestamptz{Time: local, Valid: true}).Location())

	assert.Nil(t, NullableString("  "))
	assert.Equal(t, "x", *NullableString(" x "))

	assert.Nil(t, PgUUID(nil))
	id := uuid.New()
	assert.Equal(t, &id, PgUUID(&id))

	assert.Equal(t, int32(587), Int32(587))
	assert.Equal(t, int32(math.MaxInt32), Int32(math.MaxInt32+1))
	assert.Equal(t, int32(math.MinInt32), Int32(math.MinInt32-1))

	assert.False(t, PgTimestamp(nil).Valid)
	assert.Equal(t, pgtype.Timestamptz{Time: local.UTC(), Valid: true}, PgTimestamp(&local))
}
