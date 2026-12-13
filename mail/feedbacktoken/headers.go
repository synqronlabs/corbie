// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedbacktoken

import (
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/synqronlabs/raven/mail"
)

// Outgoing RFC 8058 one-click header names and forwarding limits. Tenant URLs
// are forwarded only when the incoming message already opts into one-click
// posts, are capped in count and size, and must be absolute HTTPS URLs.
const (
	ListUnsubscribeHeader     = "List-Unsubscribe"
	ListUnsubscribePostHeader = "List-Unsubscribe-Post"
	oneClickPostValue         = "List-Unsubscribe=One-Click"
	maxTenantForwardURLs      = 2
	maxTenantURLBytes         = 2048
)

// HeaderInput contains the per-message identity used to mint a one-click URL.
type HeaderInput struct {
	Now        time.Time
	TenantID   string
	ListenerID string
	Recipient  string
	StreamType string
	MessageRef string
	TaskID     string
}

// HeaderBlock returns additional headers to prepend to a rendered SMTP message.
func (s *Signer) HeaderBlock(existing mail.Headers, input HeaderInput) (string, error) {
	if s == nil {
		return "", nil
	}
	if !strings.EqualFold(strings.TrimSpace(input.StreamType), "marketing") {
		return "", nil
	}
	tenantURLs := extractTenantOneClickURLs(existing)
	token, err := s.Sign(input.Now, Claims{
		TenantID:   strings.TrimSpace(input.TenantID),
		ListenerID: strings.TrimSpace(input.ListenerID),
		Recipient:  strings.TrimSpace(input.Recipient),
		StreamType: strings.TrimSpace(input.StreamType),
		MessageRef: strings.TrimSpace(input.MessageRef),
		TaskID:     strings.TrimSpace(input.TaskID),
		TenantURLs: tenantURLs,
	})
	if err != nil {
		return "", err
	}
	oneClickURL := strings.TrimRight(s.BaseURL(), "/") + "/v1/feedback/unsubscribe/" + url.PathEscape(token)
	return fmt.Sprintf("%s: <%s>\r\n%s: %s\r\n", ListUnsubscribeHeader, oneClickURL, ListUnsubscribePostHeader, oneClickPostValue), nil
}

func extractTenantOneClickURLs(headers mail.Headers) []string {
	if !hasOneClickPost(headers) {
		return nil
	}
	out := make([]string, 0, maxTenantForwardURLs)
	for _, header := range headers {
		if !strings.EqualFold(header.Name, ListUnsubscribeHeader) {
			continue
		}
		for _, candidate := range bracketedURLs(header.Value) {
			if len(candidate) > maxTenantURLBytes {
				continue
			}
			parsed, err := url.Parse(candidate)
			if err != nil || parsed.Scheme != "https" || parsed.Host == "" {
				continue
			}
			out = append(out, candidate)
			if len(out) >= maxTenantForwardURLs {
				return out
			}
		}
	}
	return out
}

func hasOneClickPost(headers mail.Headers) bool {
	for _, header := range headers {
		if strings.EqualFold(header.Name, ListUnsubscribePostHeader) &&
			strings.EqualFold(strings.TrimSpace(header.Value), oneClickPostValue) {
			return true
		}
	}
	return false
}

func bracketedURLs(value string) []string {
	out := []string{}
	for {
		start := strings.Index(value, "<")
		if start < 0 {
			return out
		}
		value = value[start+1:]
		end := strings.Index(value, ">")
		if end < 0 {
			return out
		}
		candidate := strings.TrimSpace(value[:end])
		if candidate != "" {
			out = append(out, candidate)
		}
		value = value[end+1:]
	}
}
