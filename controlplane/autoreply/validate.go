// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreply

import (
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	"corbie.sh/mail/autoreplytmpl"
	"corbie.sh/routing/actionvalidation"
)

// constraintReferenced is the constraint the reference-protection trigger raises when a published
// script references a template and the change would break it.
const constraintReferenced = "auto_reply_template_referenced"

// normalizeContent checks and normalizes writable template content, returning the stored form and
// the headers as JSON. The content policy runs before validation, so it checks what will be stored.
func normalizeContent(in Content) (Content, []byte, error) {
	displayName, err := api.DisplayName(in.DisplayName)
	if err != nil {
		return Content{}, nil, err
	}
	fromAddress, err := actionvalidation.ValidateMailbox(in.FromAddress, "from_address")
	if err != nil {
		return Content{}, nil, api.Invalid(err.Error())
	}
	subject, err := normalizeSubject(in.Subject)
	if err != nil {
		return Content{}, nil, err
	}
	textBody := normalizeBody(in.TextBody)
	htmlBody, err := normalizeHTMLBody(in.HTMLBody)
	if err != nil {
		return Content{}, nil, err
	}
	if textBody == nil && htmlBody == nil {
		return Content{}, nil, api.Invalid("text_body or html_body is required")
	}
	headers, rawHeaders, err := normalizeHeaders(in.Headers)
	if err != nil {
		return Content{}, nil, err
	}
	if err := autoreplytmpl.ValidateTemplateSet(subject, textBody, htmlBody, headers); err != nil {
		return Content{}, nil, api.Invalid(err.Error())
	}
	if payloadBytes(subject, textBody, htmlBody, rawHeaders) > maxTemplateBytes {
		return Content{}, nil, api.Invalid("auto reply template exceeds the 1 MiB size limit")
	}
	return Content{
		DisplayName: displayName, FromAddress: fromAddress, Subject: subject,
		TextBody: textBody, HTMLBody: htmlBody, Headers: headers,
	}, rawHeaders, nil
}

// normalizeSubject trims the subject and refuses a blank one or one that would inject a header.
func normalizeSubject(value string) (string, error) {
	subject := strings.TrimSpace(value)
	switch {
	case subject == "":
		return "", api.Invalid("subject is required")
	case strings.ContainsAny(subject, "\r\n"):
		return "", api.Invalid("subject must not contain line breaks")
	}
	return subject, nil
}

// normalizeBody trims a body and treats a blank one as absent.
func normalizeBody(value *string) *string {
	if value == nil {
		return nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil
	}
	return &trimmed
}

// normalizeHTMLBody applies the authoring-time content policy, then treats a body the policy
// emptied as absent so it cannot stand in for either body.
func normalizeHTMLBody(value *string) (*string, error) {
	body := normalizeBody(value)
	if body == nil {
		return nil, nil
	}
	sanitized, err := autoreplytmpl.SanitizeHTMLBody(*body)
	if err != nil {
		return nil, api.Invalid("html_body: " + err.Error())
	}
	return normalizeBody(&sanitized), nil
}

// normalizeHeaders canonicalizes each header name and refuses protected or injectable headers,
// returning the stored headers and their JSON column value.
func normalizeHeaders(in []autoreplytmpl.Header) ([]autoreplytmpl.Header, []byte, error) {
	headers := make([]autoreplytmpl.Header, len(in))
	for i, header := range in {
		name, err := actionvalidation.NormalizeAutoReplyHeaderName(header.Name)
		if err != nil {
			return nil, nil, api.Invalid(fmt.Sprintf("headers[%d]: %s", i, err))
		}
		if err := actionvalidation.ValidateAutoReplyHeaderValue(name, header.Value); err != nil {
			return nil, nil, api.Invalid(fmt.Sprintf("headers[%d]: %s", i, err))
		}
		headers[i] = autoreplytmpl.Header{Name: name, Value: header.Value}
	}
	raw, err := marshalHeaders(headers)
	if err != nil {
		return nil, nil, err
	}
	return headers, raw, nil
}

// payloadBytes is the stored template's size, the measure the contract's limit uses.
func payloadBytes(subject string, textBody, htmlBody *string, headers []byte) int {
	size := len(subject) + len(headers)
	if textBody != nil {
		size += len(*textBody)
	}
	if htmlBody != nil {
		size += len(*htmlBody)
	}
	return size
}

// constraintOn reports whether err violates the named Postgres constraint.
func constraintOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}
