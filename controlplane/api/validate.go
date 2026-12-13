// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
)

// Bounds and patterns shared by every resource's names and references.
const (
	maxDisplayName = 255
	maxResourceRef = 100

	// uniqueViolation is Postgres's SQLSTATE for a unique constraint violation.
	uniqueViolation = "23505"
)

var resourceRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// DisplayName trims a resource's display_name and requires it to be present and at most 255
// characters.
func DisplayName(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return "", Invalid("display_name is required", FieldError{Pointer: "/display_name", Code: "required", Detail: "display_name is required"})
	}
	if utf8.RuneCountInString(value) > maxDisplayName {
		return "", Invalid("display_name must be 255 characters or fewer",
			FieldError{Pointer: "/display_name", Code: "too_long", Detail: "display_name must be 255 characters or fewer"})
	}
	return value, nil
}

// ResourceRef trims a reference a caller chose for a resource, named field, and requires it to be
// at most 100 characters that start with a letter or digit and continue with letters, digits,
// dots, underscores, or hyphens.
func ResourceRef(field, value string) (string, error) {
	value = strings.TrimSpace(value)
	switch {
	case value == "":
		return "", Invalidf("%s is required", field)
	case len(value) > maxResourceRef:
		return "", Invalidf("%s must be 100 characters or fewer", field)
	case !resourceRefPattern.MatchString(value):
		return "", Invalidf("%s must start with a letter or digit and may contain letters, digits, dots, underscores, or hyphens", field)
	}
	return value, nil
}

// IsUniqueViolation reports whether err is a Postgres unique constraint violation, which a resource
// maps to its own conflict.
func IsUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == uniqueViolation
}
