package autoreplytmpl

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/routing/actionvalidation"
)

func TestValidateTemplateSet_AcceptsAllowedVariables(t *testing.T) {
	textBody := "Hello {{.sender.header.display_name}} for {{.mailbox.address}}"
	htmlBody := "<p>{{.message.subject}}</p>"
	headers := []actionvalidation.AutoReplyTemplateHeader{
		{Name: "X-Route", Value: "{{.route.domain}}"},
	}

	err := ValidateTemplateSet("Re: {{.message.subject}}", &textBody, &htmlBody, headers)

	require.NoError(t, err)
}

func TestValidateTemplateSet_RejectsUnknownVariable(t *testing.T) {
	textBody := "Hello {{.sender.ip}}"

	err := ValidateTemplateSet("Re: {{.message.subject}}", &textBody, nil, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "text_body:")
	assert.Contains(t, err.Error(), "map has no entry for key")
}

func TestValidateTemplateSet_RejectsInvalidTemplateSyntax(t *testing.T) {
	textBody := "Hello {{.sender.header.display_name"

	err := ValidateTemplateSet("Re: {{.message.subject}}", &textBody, nil, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "text_body:")
}
