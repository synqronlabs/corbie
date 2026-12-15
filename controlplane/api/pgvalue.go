// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"math"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
)

// TimePtr is a nullable timestamp column as a UTC time, or nil when it is null.
func TimePtr(value pgtype.Timestamptz) *time.Time {
	if !value.Valid {
		return nil
	}
	t := value.Time.UTC()
	return &t
}

// NullableString trims value and returns nil when it is blank, for an optional text column.
func NullableString(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

// PgUUID is an optional UUID as a nullable column value.
func PgUUID(value *uuid.UUID) *uuid.UUID {
	if value == nil {
		return nil
	}
	return value
}

// PgTimestamp is an optional time as a nullable UTC timestamp column value.
func PgTimestamp(value *time.Time) pgtype.Timestamptz {
	if value == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: value.UTC(), Valid: true}
}

// Int32 is n for an integer column, held to the column's range. The values it carries, such as a
// port or the length of a credential the request schema bounds, are far inside it.
func Int32(n int) int32 {
	switch {
	case n > math.MaxInt32:
		return math.MaxInt32
	case n < math.MinInt32:
		return math.MinInt32
	}
	return int32(n)
}
