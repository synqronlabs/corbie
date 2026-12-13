// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"unicode/utf8"
)

// Page sizes and token bounds, from the contract's page_size and page_token parameters.
const (
	DefaultPageSize = 100
	MaxPageSize     = 500

	pageTokenVersion  = 1
	maxPageTokenBytes = 2048
	maxCursorValue    = 4096
)

// ErrInvalidPageToken is a page_token that is not one this list issued for the same page size and
// filters: 400 invalid_page_token.
var ErrInvalidPageToken = errors.New("api: invalid page token")

// A Page is a list request's position: its size, and the sort key of the row it continues after,
// or before when Reverse is set. A list that pages forward only rejects a reversed token.
type Page struct {
	Size    int32
	Cursor  []string
	Reverse bool

	filterKey string
	fields    int
}

// PageTokens are the tokens a page returns in the X-*-Page-Token headers; each is empty when there
// is no such page.
type PageTokens struct {
	Previous string
	Next     string
	Last     string
}

// pageToken is a token's encoded form. Its fingerprint binds it to the list's filters, so a token
// from one query cannot page another.
type pageToken struct {
	Version     int      `json:"v"`
	PageSize    int32    `json:"s"`
	After       []string `json:"a"`
	Fingerprint string   `json:"f"`
	Reverse     bool     `json:"r,omitempty"`
}

// ParsePage reads a list request's page. size is the page_size the contract already bounded,
// token the page_token if any, filterKey a stable rendering of the request's filters, and fields
// the number of values in the list's sort key. navigable lists also accept the previous- and
// last-page tokens Paginate issues. Any token that does not match is ErrInvalidPageToken.
func ParsePage(size int, token, filterKey string, fields int, navigable bool) (Page, error) {
	if size < 1 || size > MaxPageSize || fields < 1 {
		return Page{}, fmt.Errorf("api: page size %d or sort key of %d fields outside the contract", size, fields)
	}
	page := Page{Size: int32(size), filterKey: filterKey, fields: fields} // #nosec G115 -- bounded above
	if token == "" {
		return page, nil
	}
	decoded, err := decodePageToken(token)
	if err != nil {
		return Page{}, err
	}
	if !page.accepts(decoded, navigable) {
		return Page{}, ErrInvalidPageToken
	}
	page.Cursor = decoded.After
	page.Reverse = decoded.Reverse
	return page, nil
}

// accepts reports whether a decoded token was issued for this list, page size, and sort key: a
// forward token names the row it continues after, and only a navigable list accepts a reversed one,
// whose empty cursor means the last page.
func (p Page) accepts(decoded pageToken, navigable bool) bool {
	if decoded.Version != pageTokenVersion || decoded.PageSize != p.Size || decoded.Fingerprint != fingerprint(p.filterKey) {
		return false
	}
	if decoded.Reverse && !navigable {
		return false
	}
	lastPage := decoded.Reverse && len(decoded.After) == 0
	if !lastPage && len(decoded.After) != p.fields {
		return false
	}
	for _, value := range decoded.After {
		if value == "" || !utf8.ValidString(value) || len(value) > maxCursorValue {
			return false
		}
	}
	return true
}

// decodePageToken decodes one token, refusing unknown fields and trailing data.
func decodePageToken(token string) (pageToken, error) {
	if len(token) > maxPageTokenBytes {
		return pageToken{}, ErrInvalidPageToken
	}
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return pageToken{}, ErrInvalidPageToken
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var decoded pageToken
	if err := decoder.Decode(&decoded); err != nil {
		return pageToken{}, ErrInvalidPageToken
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return pageToken{}, ErrInvalidPageToken
	}
	return decoded, nil
}

// HasCursor reports whether the page continues from a row, rather than starting at either end.
func (p Page) HasCursor() bool { return len(p.Cursor) > 0 }

// Limit is the number of rows to query: one more than the page, to learn whether another follows.
func (p Page) Limit() int32 { return p.Size + 1 }

// Paginate trims the rows a page's query returned to the page, restores their display order when
// the page was read backwards, and issues the tokens for the pages around it. cursor returns a
// row's sort key, with as many values as ParsePage was given fields.
func Paginate[T any](rows []T, page Page, cursor func(T) []string) ([]T, PageTokens, error) {
	more := len(rows) > int(page.Size)
	if more {
		rows = rows[:page.Size]
	}
	if page.Reverse {
		slices.Reverse(rows)
	}
	if len(rows) == 0 {
		return rows, PageTokens{}, nil
	}
	tokens, err := page.around(cursor(rows[0]), cursor(rows[len(rows)-1]), more)
	if err != nil {
		return nil, PageTokens{}, err
	}
	return rows, tokens, nil
}

// around issues the tokens for the pages before and after a page whose first and last rows have
// the given sort keys. more says the query found a row beyond the page in the direction it read.
func (p Page) around(first, last []string, more bool) (PageTokens, error) {
	earlier := (!p.Reverse && p.HasCursor()) || (p.Reverse && more)
	later := (!p.Reverse && more) || (p.Reverse && p.HasCursor())
	var tokens PageTokens
	var err error
	if earlier {
		if tokens.Previous, err = p.token(first, true); err != nil {
			return PageTokens{}, err
		}
	}
	if !later {
		return tokens, nil
	}
	if tokens.Next, err = p.token(last, false); err != nil {
		return PageTokens{}, err
	}
	if tokens.Last, err = p.token(nil, true); err != nil {
		return PageTokens{}, err
	}
	return tokens, nil
}

// token encodes the token that continues from after, backwards when reverse is set. The last page
// is a reversed token with no cursor.
func (p Page) token(after []string, reverse bool) (string, error) {
	if (!reverse || after != nil) && len(after) != p.fields {
		return "", fmt.Errorf("api: page cursor has %d values, want %d", len(after), p.fields)
	}
	for _, value := range after {
		if value == "" {
			return "", errors.New("api: page cursor has an empty value")
		}
	}
	raw, err := json.Marshal(pageToken{
		Version: pageTokenVersion, PageSize: p.Size, After: after,
		Fingerprint: fingerprint(p.filterKey), Reverse: reverse,
	})
	if err != nil {
		return "", fmt.Errorf("api: encode page token: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)
	if len(encoded) > maxPageTokenBytes {
		return "", errors.New("api: page token exceeds the contract's limit")
	}
	return encoded, nil
}

func fingerprint(filterKey string) string {
	sum := sha256.Sum256([]byte(filterKey))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
