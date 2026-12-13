// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"encoding/base64"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type row struct {
	name string
	id   string
}

func rowCursor(r row) []string { return []string{r.name, r.id} }

// rows returns n rows in sort order, named so the sort key is visible in failures.
func rows(n int) []row {
	out := make([]row, n)
	for i := range out {
		out[i] = row{name: "name-" + strconv.Itoa(100+i), id: strconv.Itoa(i)}
	}
	return out
}

// query is the rows a page's query returns from all: up to Limit rows after the cursor, or before
// it in descending order when the page is reversed, as a list's SQL does.
func query(all []row, page Page) []row {
	var out []row
	if page.Reverse {
		for i := len(all) - 1; i >= 0; i-- {
			if !page.HasCursor() || all[i].name < page.Cursor[0] {
				out = append(out, all[i])
			}
		}
	} else {
		for _, r := range all {
			if !page.HasCursor() || r.name > page.Cursor[0] {
				out = append(out, r)
			}
		}
	}
	if len(out) > int(page.Limit()) {
		out = out[:page.Limit()]
	}
	return out
}

func TestPaginateWalksForwardBackwardAndToTheLastPage(t *testing.T) {
	all := rows(5)
	const filter = "q=name"

	first, err := ParsePage(2, "", filter, 2, true)
	require.NoError(t, err)
	got, tokens, err := Paginate(query(all, first), first, rowCursor)
	require.NoError(t, err)
	assert.Equal(t, all[:2], got)
	assert.Empty(t, tokens.Previous, "the first page has no previous page")
	require.NotEmpty(t, tokens.Next)
	require.NotEmpty(t, tokens.Last)

	second, err := ParsePage(2, tokens.Next, filter, 2, true)
	require.NoError(t, err)
	got, tokens, err = Paginate(query(all, second), second, rowCursor)
	require.NoError(t, err)
	assert.Equal(t, all[2:4], got)
	require.NotEmpty(t, tokens.Previous)

	back, err := ParsePage(2, tokens.Previous, filter, 2, true)
	require.NoError(t, err)
	got, _, err = Paginate(query(all, back), back, rowCursor)
	require.NoError(t, err)
	assert.Equal(t, all[:2], got, "the previous page is shown in display order")

	last, err := ParsePage(2, tokens.Last, filter, 2, true)
	require.NoError(t, err)
	got, tokens, err = Paginate(query(all, last), last, rowCursor)
	require.NoError(t, err)
	assert.Equal(t, all[3:], got, "the last page holds the final rows")
	assert.Empty(t, tokens.Next, "the last page has no next page")
	assert.NotEmpty(t, tokens.Previous)
}

func TestPaginateAnEmptyOrShortList(t *testing.T) {
	page, err := ParsePage(10, "", "", 2, false)
	require.NoError(t, err)

	got, tokens, err := Paginate(query(nil, page), page, rowCursor)
	require.NoError(t, err)
	assert.Empty(t, got)
	assert.Equal(t, PageTokens{}, tokens)

	got, tokens, err = Paginate(query(rows(3), page), page, rowCursor)
	require.NoError(t, err)
	assert.Len(t, got, 3)
	assert.Equal(t, PageTokens{}, tokens, "a list that fits one page has no other pages")
}

func TestParsePageRejectsATokenItDidNotIssue(t *testing.T) {
	page, err := ParsePage(2, "", "q=a", 2, true)
	require.NoError(t, err)
	_, tokens, err := Paginate(query(rows(5), page), page, rowCursor)
	require.NoError(t, err)

	encode := func(v any) string {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		return base64.RawURLEncoding.EncodeToString(raw)
	}
	valid := map[string]any{"v": 1, "s": 2, "a": []string{"n", "1"}, "f": fingerprint("q=a")}
	with := func(key string, value any) string {
		token := map[string]any{}
		for k, v := range valid {
			token[k] = v
		}
		token[key] = value
		return encode(token)
	}
	cases := map[string]struct {
		token     string
		filter    string
		size      int
		navigable bool
	}{
		"other filters":           {tokens.Next, "q=b", 2, true},
		"other page size":         {tokens.Next, "q=a", 3, true},
		"previous on forward":     {tokens.Last, "q=a", 2, false},
		"not base64":              {"!!!", "q=a", 2, true},
		"not JSON":                {base64.RawURLEncoding.EncodeToString([]byte("nope")), "q=a", 2, true},
		"unknown field":           {with("x", 1), "q=a", 2, true},
		"trailing data":           {base64.RawURLEncoding.EncodeToString([]byte(`{"v":1,"s":2,"a":["n","1"],"f":"` + fingerprint("q=a") + `"} {}`)), "q=a", 2, true},
		"other version":           {with("v", 2), "q=a", 2, true},
		"short sort key":          {with("a", []string{"n"}), "q=a", 2, true},
		"empty cursor value":      {with("a", []string{"", "1"}), "q=a", 2, true},
		"oversized cursor value":  {with("a", []string{strings.Repeat("n", maxCursorValue+1), "1"}), "q=a", 2, true},
		"longer than the limit":   {strings.Repeat("a", maxPageTokenBytes+1), "q=a", 2, true},
		"forward without a value": {with("a", []string{}), "q=a", 2, true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParsePage(tc.size, tc.token, tc.filter, 2, tc.navigable)
			require.ErrorIs(t, err, ErrInvalidPageToken)
		})
	}

	_, err = ParsePage(2, encode(valid), "q=a", 2, false)
	require.NoError(t, err, "a well-formed token for the same list is accepted")
}

func TestParsePageRejectsASizeOutsideTheContract(t *testing.T) {
	for _, size := range []int{0, MaxPageSize + 1} {
		_, err := ParsePage(size, "", "", 1, false)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrInvalidPageToken, "the contract bounds page_size before a handler sees it")
	}
}

func TestPaginateRefusesACursorOfTheWrongShape(t *testing.T) {
	page, err := ParsePage(1, "", "", 2, false)
	require.NoError(t, err)
	_, _, err = Paginate(rows(2), page, func(row) []string { return []string{"only-one"} })
	require.Error(t, err)
	_, _, err = Paginate(rows(2), page, func(row) []string { return []string{"", "1"} })
	require.Error(t, err)
}
