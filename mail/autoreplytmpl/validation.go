// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreplytmpl

import (
	"bytes"
	"fmt"
	htmltemplate "html/template"
	texttemplate "text/template"
)

// ValidationData returns the representative template data used to validate
// auto-reply subject, body, and header templates. Unknown keys fail at render
// time so misspelled fields are caught before activation.
func ValidationData() map[string]any {
	return map[string]any{
		"reply": map[string]any{
			"accepted_at_utc": "2026-01-02T15:04:05Z",
		},
		"sender": map[string]any{
			"envelope": map[string]any{
				"address": "sender@example.net",
			},
			"header": map[string]any{
				"address":      "sender@example.net",
				"display_name": "Sender",
			},
		},
		"message": map[string]any{
			"subject": "Hello from Corbie",
		},
		"mailbox": map[string]any{
			"address":    "support@example.com",
			"local_part": "support",
			"domain":     "example.com",
		},
		"route": map[string]any{
			"domain": "example.com",
		},
	}
}

// ParseTextTemplate parses a text auto-reply template with strict missing-key
// handling so unknown fields fail at parse time.
func ParseTextTemplate(source string, name string) (*texttemplate.Template, error) {
	return texttemplate.New(name).Option("missingkey=error").Parse(source)
}

// ParseHTMLTemplate parses an HTML auto-reply template with strict missing-key
// handling so unknown fields fail at parse time.
func ParseHTMLTemplate(source string, name string) (*htmltemplate.Template, error) {
	return htmltemplate.New(name).Option("missingkey=error").Parse(source)
}

// RenderTextTemplate parses and executes a text template against data,
// returning the rendered output or the parse/execute failure.
func RenderTextTemplate(source string, data any, name string) (string, error) {
	tmpl, err := ParseTextTemplate(source, name)
	if err != nil {
		return "", err
	}
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, data); err != nil {
		return "", err
	}
	return rendered.String(), nil
}

// RenderHTMLTemplate parses and executes an HTML template against data,
// returning the rendered output or the parse/execute failure.
func RenderHTMLTemplate(source string, data any, name string) (string, error) {
	tmpl, err := ParseHTMLTemplate(source, name)
	if err != nil {
		return "", err
	}
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, data); err != nil {
		return "", err
	}
	return rendered.String(), nil
}

// Header holds one validated template-generated header.
type Header struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ValidateTemplateSet renders the subject, optional bodies, and headers
// against representative data so invalid template syntax or unknown fields
// are rejected before the set is stored.
func ValidateTemplateSet(subject string, textBody, htmlBody *string, headers []Header) error {
	data := ValidationData()
	if _, err := RenderTextTemplate(subject, data, "subject"); err != nil {
		return fmt.Errorf("subject: %w", err)
	}
	if textBody != nil {
		if _, err := RenderTextTemplate(*textBody, data, "text_body"); err != nil {
			return fmt.Errorf("text_body: %w", err)
		}
	}
	if htmlBody != nil {
		if _, err := RenderHTMLTemplate(*htmlBody, data, "html_body"); err != nil {
			return fmt.Errorf("html_body: %w", err)
		}
	}
	for index, header := range headers {
		if _, err := RenderTextTemplate(header.Value, data, fmt.Sprintf("header_%d", index)); err != nil {
			return fmt.Errorf("headers[%d]: %w", index, err)
		}
	}
	return nil
}
