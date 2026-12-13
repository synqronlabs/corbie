// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreply

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/mail/autoreplytmpl"
)

// TestNormalizeContentStoresSanitizedHTMLBody ports mxRaven's authoring-time content policy test:
// active content is removed before storage and no headers marshal as an empty array.
func TestNormalizeContentStoresSanitizedHTMLBody(t *testing.T) {
	htmlBody := `<p onclick="steal()">Hi {{.mailbox.address}}</p><script>alert(1)</script>`

	content, headers, err := normalizeContent(Content{
		DisplayName: "Support",
		FromAddress: "Support <support@example.com>",
		Subject:     "Re: {{.message.subject}}",
		HTMLBody:    &htmlBody,
	})

	require.NoError(t, err)
	require.NotNil(t, content.HTMLBody)
	assert.Equal(t, `<p>Hi {{.mailbox.address}}</p>`, *content.HTMLBody)
	assert.Equal(t, "[]", string(headers))
}

// TestNormalizeContentDropsHTMLBodyEmptiedByPolicy ports mxRaven's case: a body the policy removed
// entirely cannot stand in for both bodies.
func TestNormalizeContentDropsHTMLBodyEmptiedByPolicy(t *testing.T) {
	htmlBody := `<script>alert(1)</script>`

	_, _, err := normalizeContent(Content{
		DisplayName: "Support",
		FromAddress: "Support <support@example.com>",
		Subject:     "Re: {{.message.subject}}",
		HTMLBody:    &htmlBody,
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "text_body or html_body is required")
}

// TestNormalizeContentRejectsAlteredTemplateAction ports mxRaven's case: the content policy must
// not rewrite a template action inside an HTML attribute.
func TestNormalizeContentRejectsAlteredTemplateAction(t *testing.T) {
	htmlBody := `<a href="https://example.com/{{.route.domain}}">x</a>`

	_, _, err := normalizeContent(Content{
		DisplayName: "Support",
		FromAddress: "Support <support@example.com>",
		Subject:     "Re: {{.message.subject}}",
		HTMLBody:    &htmlBody,
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "html_body:")
	assert.Contains(t, err.Error(), "template action")
}

func TestNormalizeContentValidatesHeaders(t *testing.T) {
	textBody := "Thanks"
	content := Content{
		DisplayName: "Support", FromAddress: "support@example.com", Subject: "Re: hi",
		TextBody: &textBody,
		Headers:  []autoreplytmpl.Header{{Name: "From", Value: "someone@example.com"}},
	}

	_, _, err := normalizeContent(content)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "protected")

	content.Headers = []autoreplytmpl.Header{{Name: "X-Acme", Value: "line\r\ninjected"}}
	_, _, err = normalizeContent(content)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "line breaks")

	content.Headers = []autoreplytmpl.Header{{Name: "X-Acme", Value: "support"}}
	_, raw, err := normalizeContent(content)
	require.NoError(t, err)
	assert.JSONEq(t, `[{"name":"X-Acme","value":"support"}]`, string(raw))
}

func TestNormalizeContentAppliesSizeLimit(t *testing.T) {
	textBody := "Thanks"
	body := strings.Repeat("a", maxTemplateBytes)

	_, _, err := normalizeContent(Content{
		DisplayName: "Support", FromAddress: "support@example.com", Subject: "Re: hi",
		TextBody: &textBody, HTMLBody: &body,
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "1 MiB size limit")
}

func TestNormalizeContentRequiresSubject(t *testing.T) {
	textBody := "Thanks"

	_, _, err := normalizeContent(Content{
		DisplayName: "Support", FromAddress: "support@example.com", Subject: "  ",
		TextBody: &textBody,
	})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "subject is required")
}
