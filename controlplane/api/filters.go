// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"strings"
	"time"
	"unicode/utf8"
)

// Search query bounds for every list's q parameter.
const (
	minSearchQuery = 3
	maxSearchQuery = 200
)

// likeEscaper escapes the characters LIKE treats specially, so a query matches only itself.
var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

// SearchPattern turns a list's q parameter into a case-insensitive LIKE pattern that matches the
// query anywhere. A blank query is no filter (nil); a query outside the length bounds is
// 400 invalid_request, which every list operation declares.
func SearchPattern(q string) (*string, error) {
	query := strings.TrimSpace(q)
	if query == "" {
		return nil, nil
	}
	if n := utf8.RuneCountInString(query); n < minSearchQuery || n > maxSearchQuery {
		return nil, InvalidRequestf("q must be between %d and %d characters", minSearchQuery, maxSearchQuery)
	}
	pattern := "%" + likeEscaper.Replace(strings.ToLower(query)) + "%"
	return &pattern, nil
}

// TimeRange requires from to be before to when both are set; fromName and toName are the
// parameters' names, for the message.
func TimeRange(fromName string, from *time.Time, toName string, to *time.Time) error {
	if from != nil && to != nil && !from.Before(*to) {
		return Invalidf("%s must be before %s", fromName, toName)
	}
	return nil
}

// OptionalText trims value and returns nil when it is blank, or a validation error when it is
// longer than maxLength characters.
func OptionalText(name, value string, maxLength int) (*string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	if utf8.RuneCountInString(value) > maxLength {
		return nil, Invalidf("%s must not exceed %d characters", name, maxLength)
	}
	return &value, nil
}
