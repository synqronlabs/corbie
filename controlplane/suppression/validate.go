// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"errors"
	"fmt"
	"strings"

	"corbie.sh/mail/mailaddr"
)

// The request field the API names, for validation messages.
const fieldEmailAddress = "email_address"

// The suppression reasons the contract allows.
const (
	reasonUnsubscribe     = "unsubscribe"
	reasonBounce          = "bounce"
	reasonHardBounce      = "hard_bounce"
	reasonSpamComplaint   = "spam_complaint"
	reasonPolicyViolation = "policy_violation"
)

// address is a parsed suppression address: the lowercased form stored and shown, and the
// provider-canonical mailbox identity the unique row is keyed on.
type address struct {
	Address   string
	Canonical string
}

// normalizeAddress parses an envelope address with the core address policy. A blank value, a parse
// failure, or a mailbox longer than the stored column is an error naming the API's field.
func normalizeAddress(value string) (address, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return address{}, fmt.Errorf("%s is required", fieldEmailAddress)
	}
	mailbox, err := mailaddr.ParseEnvelope(trimmed)
	if err != nil {
		return address{}, fmt.Errorf("%s: parse address %q: %w", fieldEmailAddress, value, err)
	}
	normalized := strings.ToLower(strings.TrimSpace(mailbox.String()))
	if normalized == "" {
		return address{}, fmt.Errorf("%s is required", fieldEmailAddress)
	}
	if len(normalized) > mailaddr.MaxStoredLength {
		return address{}, fmt.Errorf("%s must be %d characters or fewer", fieldEmailAddress, mailaddr.MaxStoredLength)
	}
	return address{Address: normalized, Canonical: mailaddr.CanonicalString(mailbox)}, nil
}

// normalizeExistingAddress parses an address a path names. A bad path address is a malformed
// request rather than a validation failure of a request body.
func normalizeExistingAddress(value string) (address, error) {
	parsed, err := normalizeAddress(value)
	if err != nil {
		return address{}, fmt.Errorf("%w: %w", ErrInvalidAddress, err)
	}
	return parsed, nil
}

// normalizeTenantReason trims a tenant suppression reason. A missing or blank reason clears it; any
// other value must be one the contract allows.
func normalizeTenantReason(value *string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil, nil
	}
	switch trimmed {
	case reasonUnsubscribe, reasonBounce:
		return &trimmed, nil
	default:
		return nil, errors.New("reason must be 'unsubscribe' or 'bounce'")
	}
}

// normalizeGlobalReason trims a global suppression reason. A missing or blank reason clears it; any
// other value must be one the contract allows.
func normalizeGlobalReason(value *string) (*string, error) {
	if value == nil {
		return nil, nil
	}
	trimmed := strings.TrimSpace(*value)
	if trimmed == "" {
		return nil, nil
	}
	switch trimmed {
	case reasonHardBounce, reasonSpamComplaint, reasonPolicyViolation:
		return &trimmed, nil
	default:
		return nil, errors.New("reason must be 'hard_bounce', 'spam_complaint', or 'policy_violation'")
	}
}
