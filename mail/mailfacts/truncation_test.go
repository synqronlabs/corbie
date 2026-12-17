// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mailfacts

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/mail"
)

func TestTextReportsTruncationFromTheRequestedLimit(t *testing.T) {
	content := ContentFromParts("hello world", "", nil)

	text, truncated, ok := content.Text(5)
	require.True(t, ok)
	assert.Equal(t, "hello", text)
	assert.True(t, truncated)

	text, truncated, ok = content.Text(11)
	require.True(t, ok)
	assert.Equal(t, "hello world", text)
	assert.False(t, truncated)
}

func TestTextReportsTruncationPastTheBodyReadCaps(t *testing.T) {
	plain := ContentFromParts(strings.Repeat("a", MaxBodyTextBytes+5), "", nil)
	text, truncated, ok := plain.Text(MaxBodyTextBytes)
	require.True(t, ok)
	assert.Len(t, text, MaxBodyTextBytes)
	assert.True(t, truncated)

	html := strings.Repeat("<p>padding</p>", maxHTMLBytes/14+1) + "<p>late</p>"
	path := writeBody(t, "--b\nContent-Type: text/html\n\n"+html+"\n--b--\n")
	fromFile := ContentFromFile(multipartHeaders("b"), func() (io.ReadCloser, error) { return os.Open(path) })
	_, truncated, ok = fromFile.Text(MaxBodyTextBytes)
	require.True(t, ok)
	assert.True(t, truncated)
}

func TestTextReportsTruncationFromTheHTMLExtractionLimit(t *testing.T) {
	body := "<p>" + strings.Repeat("a", MaxBodyTextBytes) + "</p><p>more</p>"
	content := ContentFromParts("", body, nil)
	text, truncated, ok := content.Text(MaxBodyTextBytes)
	require.True(t, ok)
	assert.Len(t, text, MaxBodyTextBytes)
	assert.True(t, truncated)
}

func TestTextDoesNotReportTruncationForCompleteHTMLAtTheLimit(t *testing.T) {
	exact := strings.Repeat("a", MaxBodyTextBytes)
	documents := map[string]string{
		"plain":           exact,
		"wrapped":         "<html><body><p>" + exact + "</p></body></html>",
		"trailing blocks": exact + "<p></p><br>",
	}
	for name, document := range documents {
		t.Run(name, func(t *testing.T) {
			text, truncated, ok := ContentFromParts("", document, nil).Text(MaxBodyTextBytes)
			require.True(t, ok)
			assert.Len(t, text, MaxBodyTextBytes)
			assert.False(t, truncated)
		})
	}
}

func TestLookupExposesTextTruncationFact(t *testing.T) {
	facts := &Facts{Content: ContentFromParts("hello", "", nil)}
	value, ok := facts.Lookup("body.text:3")
	require.True(t, ok)
	assert.Equal(t, map[string]any{"text": "hel", "truncated": true}, value)
}

func attachmentMessage(t *testing.T, count int) Content {
	t.Helper()
	var body strings.Builder
	for i := range count {
		fmt.Fprintf(&body, "--b\nContent-Type: text/csv\nContent-Disposition: attachment; filename=\"f%d.csv\"\n\nx\n", i)
	}
	body.WriteString("--b--\n")
	path := writeBody(t, body.String())
	return ContentFromFile(multipartHeaders("b"), func() (io.ReadCloser, error) { return os.Open(path) })
}

func TestAttachmentsReportTruncationJustPastTheCap(t *testing.T) {
	atCap := attachmentMessage(t, MaxAttachments).Attachments()
	assert.Len(t, atCap.Items, MaxAttachments)
	assert.Equal(t, MaxAttachments, atCap.Count)
	assert.False(t, atCap.Truncated)

	pastCap := attachmentMessage(t, MaxAttachments+1).Attachments()
	assert.Len(t, pastCap.Items, MaxAttachments)
	assert.Equal(t, MaxAttachments+1, pastCap.Count)
	assert.True(t, pastCap.Truncated)
}

func TestAttachmentsPastTheWalkLimitAreTruncated(t *testing.T) {
	list := attachmentMessage(t, bodyWalkMaxParts+1).Attachments()
	assert.True(t, list.Truncated, "parts the walk never reached may hold attachments")
}

func htmlLinks(anchors []string) Links {
	return ContentFromParts("", strings.Join(anchors, "\n"), nil).Links()
}

func TestLinksReportTruncationJustPastEachCap(t *testing.T) {
	urls := func(count int) []string {
		out := make([]string, count)
		for i := range out {
			out[i] = fmt.Sprintf(`<a href="https://one.example.com/%d">x</a>`, i)
		}
		return out
	}
	hosts := func(count int) []string {
		out := make([]string, count)
		for i := range out {
			out[i] = fmt.Sprintf(`<a href="https://h%d.example.com/">x</a>`, i)
		}
		return out
	}
	mismatched := func(count int) []string {
		out := make([]string, count)
		for i := range out {
			out[i] = fmt.Sprintf(`<a href="https://evil.example.net/%d">bank%d.example.com</a>`, i, i)
		}
		return out
	}

	for name, tc := range map[string]struct {
		atCap, pastCap []string
		count          func(Links) int
		list           func(Links) int
		limit          int
	}{
		"urls":       {urls(MaxLinkURLs), urls(MaxLinkURLs + 1), func(l Links) int { return l.URLCount }, func(l Links) int { return len(l.URLs) }, MaxLinkURLs},
		"hosts":      {hosts(MaxLinkHosts), hosts(MaxLinkHosts + 1), func(l Links) int { return l.HostCount }, func(l Links) int { return len(l.Hosts) }, MaxLinkHosts},
		"mismatched": {mismatched(MaxLinkMismatches), mismatched(MaxLinkMismatches + 1), func(l Links) int { return l.MismatchedCount }, func(l Links) int { return len(l.Mismatched) }, MaxLinkMismatches},
	} {
		t.Run(name, func(t *testing.T) {
			atCap := htmlLinks(tc.atCap)
			assert.Equal(t, tc.limit, tc.list(atCap))
			assert.Equal(t, tc.limit, tc.count(atCap))
			assert.False(t, atCap.Truncated)

			pastCap := htmlLinks(tc.pastCap)
			assert.Equal(t, tc.limit, tc.list(pastCap))
			assert.Equal(t, tc.limit+1, tc.count(pastCap))
			assert.True(t, pastCap.Truncated)
		})
	}
}

func TestLinksPastTheHTMLReadLimitAreTruncated(t *testing.T) {
	html := strings.Repeat("<p>padding</p>", maxHTMLBytes/14+1) + `<a href="https://late.example.com/">x</a>`
	path := writeBody(t, "--b\nContent-Type: text/html\n\n"+html+"\n--b--\n")
	content := ContentFromFile(multipartHeaders("b"), func() (io.ReadCloser, error) { return os.Open(path) })
	links := content.Links()
	assert.NotContains(t, links.Hosts, "late.example.com")
	assert.True(t, links.Truncated)
}

func TestLookupExposesTruncationFacts(t *testing.T) {
	attachments := make([]Attachment, MaxAttachments+1)
	for i := range attachments {
		attachments[i] = Attachment{Filename: fmt.Sprintf("f%d.txt", i)}
	}
	facts := &Facts{Content: ContentFromParts("https://a.example.com", "", attachments)}

	value, ok := facts.Lookup("body.attachments")
	require.True(t, ok)
	fact := value.(map[string]any)
	assert.Len(t, fact["items"], MaxAttachments)
	assert.Equal(t, true, fact["truncated"])
	assert.Equal(t, MaxAttachments+1, fact["count"])

	value, ok = facts.Lookup("body.links")
	require.True(t, ok)
	links := value.(map[string]any)
	assert.Equal(t, false, links["truncated"])
	assert.Equal(t, 1, links["url_count"])
	assert.Equal(t, 1, links["host_count"])
	assert.Equal(t, 0, links["mismatched_count"])
}

func fromFacts(values ...string) map[string]any {
	headers := mail.Headers{}
	for _, value := range values {
		headers = append(headers, mail.Header{Name: "From", Value: value})
	}
	return (&Facts{Headers: headers}).from()
}

func TestFromWithSeveralMailboxesExposesTheFirst(t *testing.T) {
	from := fromFacts(`"CEO" <ceo@yourco.example>, x@evil.example`)
	assert.Equal(t, "ceo@yourco.example", from["address"])
	assert.Equal(t, "yourco.example", from["domain"])
	assert.Equal(t, "ceo", from["local_part"])
	assert.Equal(t, 2, from["mailbox_count"])
	assert.Equal(t, 1, from["count"])
}

func TestFromCountsHeadersAndMailboxesSeparately(t *testing.T) {
	from := fromFacts("a@one.example", "b@two.example")
	assert.Equal(t, "a@one.example", from["address"])
	assert.Equal(t, 1, from["mailbox_count"], "mailboxes are counted in the first From header")
	assert.Equal(t, 2, from["count"])

	unparsable := fromFacts("not an address")
	assert.Empty(t, unparsable["address"])
	assert.Equal(t, 0, unparsable["mailbox_count"])

	absent := fromFacts()
	assert.Equal(t, 0, absent["mailbox_count"])
	assert.Equal(t, 0, absent["count"])
}
