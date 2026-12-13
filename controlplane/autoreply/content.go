// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreply

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"corbie.sh/mail/autoreplytmpl"
	"corbie.sh/routing/actionvalidation"
	db "corbie.sh/store/postgres/gen"
)

// MaskedField is the shape of a stored text field: whether it holds anything, and how many runes
// it holds. The content itself is never listed.
type MaskedField struct {
	Present bool
	Length  int
}

// ContentSummary is what a template read shows instead of its content.
type ContentSummary struct {
	Subject     MaskedField
	TextBody    MaskedField
	HTMLBody    MaskedField
	HeaderCount int
}

// summarize masks the stored content's fields and counts its headers.
func summarize(row db.AutoReplyTemplate) (ContentSummary, error) {
	headers, err := decodeHeaders(row.Headers)
	if err != nil {
		return ContentSummary{}, err
	}
	summary := ContentSummary{Subject: mask(row.Subject), HeaderCount: len(headers)}
	if row.TextBody != nil {
		summary.TextBody = mask(*row.TextBody)
	}
	if row.HtmlBody != nil {
		summary.HTMLBody = mask(*row.HtmlBody)
	}
	return summary, nil
}

// mask reports whether a trimmed value holds anything and its rune length.
func mask(value string) MaskedField {
	trimmed := strings.TrimSpace(value)
	return MaskedField{Present: trimmed != "", Length: utf8.RuneCountInString(trimmed)}
}

// decodeHeaders reads the stored headers column. An absent or null column is no headers.
func decodeHeaders(raw []byte) ([]autoreplytmpl.Header, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var headers []autoreplytmpl.Header
	if err := actionvalidation.DecodeInto(trimmed, &headers); err != nil {
		return nil, fmt.Errorf("autoreply: decode stored headers: %w", err)
	}
	return headers, nil
}

// marshalHeaders is the headers column's stored JSON; no headers are an empty array, not null.
func marshalHeaders(headers []autoreplytmpl.Header) ([]byte, error) {
	if len(headers) == 0 {
		return []byte("[]"), nil
	}
	raw, err := json.Marshal(headers)
	if err != nil {
		return nil, fmt.Errorf("autoreply: encode headers: %w", err)
	}
	return raw, nil
}
