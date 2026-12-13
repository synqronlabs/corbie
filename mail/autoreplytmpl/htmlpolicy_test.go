// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreplytmpl

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSanitizeHTMLBodyRemovesActiveContent(t *testing.T) {
	source := `<p onclick="steal()">Hi</p>` +
		`<script>alert(1)</script>` +
		`<style>body{display:none}</style>` +
		`<form action="https://evil.example"><input name="password"></form>` +
		`<iframe src="https://evil.example"></iframe>` +
		`<object data="https://evil.example"></object><embed src="https://evil.example">` +
		`<a href="javascript:alert(1)">js</a>` +
		`<a href="data:text/html;base64,PHNjcmlwdD4=">data</a>` +
		`<img src="javascript:alert(1)">`

	sanitized, err := SanitizeHTMLBody(source)

	require.NoError(t, err)
	assert.Contains(t, sanitized, "<p>Hi</p>")
	for _, removed := range []string{
		"onclick", "<script", "<style", "<form", "<input", "<iframe",
		"<object", "<embed", "javascript:", "data:text/html",
	} {
		assert.NotContains(t, sanitized, removed)
	}
}

func TestSanitizeHTMLBodyKeepsInlineStyledEmailHTML(t *testing.T) {
	source := `<table style="border-collapse:collapse">` +
		`<tr><td style="color:#333;padding:10px;">Hello {{.mailbox.address}}</td></tr>` +
		`</table>`

	sanitized, err := SanitizeHTMLBody(source)

	require.NoError(t, err)
	assert.Contains(t, sanitized, `<table style="border-collapse: collapse">`)
	assert.Contains(t, sanitized, "color: #333")
	assert.Contains(t, sanitized, "padding: 10px")
	assert.Contains(t, sanitized, "{{.mailbox.address}}")
}

func TestSanitizeHTMLBodyKeepsTemplateActions(t *testing.T) {
	source := `<p>{{.sender.header.display_name}}</p>` +
		`<a href="mailto:{{.sender.envelope.address}}">mail</a>` +
		`<p>{{"quoted"}}</p>`

	sanitized, err := SanitizeHTMLBody(source)

	require.NoError(t, err)
	assert.Contains(t, sanitized, "<p>{{.sender.header.display_name}}</p>")
	assert.Contains(t, sanitized, `href="mailto:{{.sender.envelope.address}}"`)
	assert.Contains(t, sanitized, "{{")
}

func TestSanitizeHTMLBodyRejectsAlteredTemplateAction(t *testing.T) {
	tests := []struct {
		name   string
		source string
	}{
		{name: "link destination", source: `<a href="https://example.com/{{.route.domain}}">x</a>`},
		{name: "image source", source: `<img src="https://example.com/{{.mailbox.address}}">`},
		{name: "image alt text", source: `<img src="https://example.com/pixel.png" alt="{{.message.subject}}">`},
		{name: "inline style", source: `<p style="color: {{.message.subject}}">x</p>`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sanitized, err := SanitizeHTMLBody(test.source)

			require.Error(t, err)
			assert.Empty(t, sanitized)
			assert.Contains(t, err.Error(), "template action")
		})
	}
}
