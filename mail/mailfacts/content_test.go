// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mailfacts

import (
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/mail"
)

func openFile(t *testing.T, path string) BodyOpener {
	t.Helper()
	return func() (io.ReadCloser, error) { return os.Open(path) }
}

func writeBody(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "body")
	require.NoError(t, os.WriteFile(path, []byte(strings.ReplaceAll(body, "\n", "\r\n")), 0o600))
	return path
}

func multipartHeaders(boundary string) mail.Headers {
	return mail.Headers{{Name: "Content-Type", Value: `multipart/mixed; boundary="` + boundary + `"`}}
}

func invoiceMessage(t *testing.T) (mail.Headers, string) {
	t.Helper()
	pdf := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("%PDF", 300)))
	body := `--outer
Content-Type: multipart/alternative; boundary="alt"

--alt
Content-Type: text/plain; charset=utf-8

Your invoice is ready: https://billing.example.com/inv/42.
Questions? https://help.example.com
--alt
Content-Type: text/html; charset=utf-8

<html><head><title>ignored</title><style>p{}</style></head><body>
<p>Your invoice is <b>ready</b>.</p>
<a href="https://billing.example.com/inv/42">View invoice</a>
<a href="https://evil.example.net/login">https://www.paypal.com/account</a>
<script>var x = "not text";</script>
</body></html>
--alt--
--outer
Content-Type: application/pdf; name="invoice-42.pdf"
Content-Disposition: attachment; filename="invoice-42.pdf"
Content-Transfer-Encoding: base64

` + pdf + `
--outer
Content-Type: image/png
Content-Disposition: inline; filename="logo.png"

PNGDATA
--outer--
`
	return multipartHeaders("outer"), writeBody(t, body)
}

func TestContentFromFileReadsTextAttachmentsAndLinks(t *testing.T) {
	headers, path := invoiceMessage(t)
	content := ContentFromFile(headers, openFile(t, path))

	text, truncated, ok := content.Text(MaxBodyTextBytes)
	require.True(t, ok)
	assert.False(t, truncated)
	assert.Contains(t, text, "Your invoice is ready: https://billing.example.com/inv/42.")

	attachments := content.Attachments().Items
	require.Len(t, attachments, 2)
	assert.Equal(t, Attachment{Filename: "invoice-42.pdf", ContentType: "application/pdf", SizeBytes: 1200}, attachments[0], "size is the decoded size")
	assert.Equal(t, "logo.png", attachments[1].Filename)
	assert.True(t, attachments[1].Inline)

	links := content.Links()
	assert.Equal(t, []string{
		"https://billing.example.com/inv/42",
		"https://help.example.com",
		"https://evil.example.net/login",
	}, links.URLs, "deduplicated across the text and HTML parts, trailing punctuation trimmed")
	assert.Equal(t, []string{"billing.example.com", "help.example.com", "evil.example.net"}, links.Hosts)
	assert.Equal(t, []LinkMismatch{{TextHost: "www.paypal.com", HrefHost: "evil.example.net"}}, links.Mismatched,
		"only the link whose visible domain differs from its target is flagged")
}

func TestContentTextFallsBackToHTML(t *testing.T) {
	body := `--b
Content-Type: text/html

<html><head><style>.x{}</style></head><body><p>Hello <b>there</b></p><p>Second   line</p><script>alert(1)</script></body></html>
--b--
`
	content := ContentFromFile(multipartHeaders("b"), func() (io.ReadCloser, error) { return os.Open(writeBody(t, body)) })
	text, truncated, ok := content.Text(MaxBodyTextBytes)
	require.True(t, ok)
	assert.False(t, truncated)
	assert.Equal(t, "Hello there\n\nSecond line", text)

	text, truncated, ok = content.Text(5)
	require.True(t, ok)
	assert.True(t, truncated)
	assert.Equal(t, "Hello", text)
}

func TestContentWithoutTextPartsReportsAbsentText(t *testing.T) {
	body := `--b
Content-Type: application/zip
Content-Disposition: attachment; filename="a.zip"

PK
--b--
`
	content := ContentFromFile(multipartHeaders("b"), func() (io.ReadCloser, error) { return os.Open(writeBody(t, body)) })
	_, truncated, ok := content.Text(100)
	assert.False(t, ok)
	assert.False(t, truncated)
	require.Len(t, content.Attachments().Items, 1)
	assert.Empty(t, content.Links().URLs)
}

func TestContentCapsAttachments(t *testing.T) {
	var body strings.Builder
	for i := range MaxAttachments + 5 {
		body.WriteString("--b\nContent-Type: text/csv\nContent-Disposition: attachment; filename=\"f" + string(rune('a'+i%26)) + ".csv\"\n\nx\n")
	}
	body.WriteString("--b--\n")
	content := ContentFromFile(multipartHeaders("b"), func() (io.ReadCloser, error) { return os.Open(writeBody(t, body.String())) })
	assert.LessOrEqual(t, len(content.Attachments().Items), MaxAttachments)
}

func TestContentFromPartsMatchesTheSpoolShape(t *testing.T) {
	content := ContentFromParts("", `<a href="https://x.example.org/a">Visit bank.example.com</a>`,
		[]Attachment{{Filename: "a.pdf", ContentType: "application/pdf", SizeBytes: 10}})
	text, truncated, ok := content.Text(100)
	require.True(t, ok)
	assert.False(t, truncated)
	assert.Equal(t, "Visit bank.example.com", text)
	assert.Equal(t, []string{"x.example.org"}, content.Links().Hosts)
	assert.Equal(t, []LinkMismatch{{TextHost: "bank.example.com", HrefHost: "x.example.org"}}, content.Links().Mismatched)
	assert.Len(t, content.Attachments().Items, 1)
}

func TestLookupExposesContentFacts(t *testing.T) {
	facts := &Facts{Content: ContentFromParts("hi https://a.example.com", "", []Attachment{{Filename: "f.txt", ContentType: "text/plain", SizeBytes: 3}})}
	attachments, ok := facts.Lookup("body.attachments")
	require.True(t, ok)
	assert.Equal(t, []any{map[string]any{"filename": "f.txt", "content_type": "text/plain", "size_bytes": int64(3), "inline": false}}, attachments.(map[string]any)["items"])
	links, ok := facts.Lookup("body.links")
	require.True(t, ok)
	assert.Equal(t, []any{"a.example.com"}, links.(map[string]any)["hosts"])

	_, ok = (&Facts{}).Lookup("body.links")
	assert.False(t, ok, "without body access the content facts are absent")
}

// A sender must not be able to hide an HTML-only body from a classifier with
// markup that never closes a skipped element.
func TestHTMLTextCannotBeHiddenByUnclosedOrSelfClosingElements(t *testing.T) {
	for name, document := range map[string]string{
		"unclosed head":       `<html><head><meta charset="utf-8"><body><p>Wire the funds today</p></body></html>`,
		"self-closing script": `<script/><p>Wire the funds today</p>`,
		"self-closing style":  `<style/><p>Wire the funds today</p>`,
	} {
		t.Run(name, func(t *testing.T) {
			// A self-closing script or style opens a raw-text element, as in a
			// browser; its remainder is then reported as text, not dropped.
			assert.Contains(t, htmlText(document), "Wire the funds today")
		})
	}
}
