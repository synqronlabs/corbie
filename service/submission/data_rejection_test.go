// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestSubmissionFailureNeedsSupportReference(t *testing.T) {
	tests := []struct {
		name   string
		reason string
		want   bool
	}{
		{name: "infrastructure failure", reason: "egress_task_publish_failed", want: true},
		{name: "generated headers invalid", reason: "invalid_headers_after_message_id", want: true},
		{name: "client headers invalid", reason: "invalid_headers", want: false},
		{name: "policy rejection", reason: "routing_reject", want: false},
		{name: "rate limit", reason: "rate_limited", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := submissionFailureNeedsSupportReference(tt.reason); got != tt.want {
				t.Fatalf("submissionFailureNeedsSupportReference(%q) = %t, want %t", tt.reason, got, tt.want)
			}
		})
	}
}

func TestSubmissionRejectionLogCauseRedactsParserInput(t *testing.T) {
	secret := `private.person+campaign@example.test`

	assert.Equal(t, "address_list_parse_failed", submissionRejectionLogCause("bcc_processing_failed", errors.New("mail: missing '@' in address "+secret)))
	assert.Equal(t, "header_validation_failed", submissionRejectionLogCause("invalid_headers", errors.New("invalid header value: "+secret)))
	assert.Equal(t, "mime_validation_failed", submissionRejectionLogCause("invalid_body", errors.New("invalid MIME boundary "+secret)))
	assert.Equal(t, "publish unavailable", submissionRejectionLogCause("egress_task_publish_failed", errors.New("publish unavailable")))
}

func TestSubmissionRejectionLogCausePreservesSendingDomainLookupCause(t *testing.T) {
	underlying := errors.New("database timeout")
	cause := fmt.Errorf("%w: lookup tenant sending domain %q: %w", errSendingDomainLookup, "customer.example", underlying)

	logCause := submissionRejectionLogCause("sending_domain_lookup_failed", cause)

	assert.Equal(t, "database timeout", logCause)
	assert.NotContains(t, logCause, "customer.example")
}
