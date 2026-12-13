// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package mailaddr is Corbie's single email-address policy.
//
// Every mail path parses addresses with raven's RFC 5321/5322 parser so the
// SMTP transport and the control plane agree on what a valid address is.
// Envelope addresses (MAIL FROM, RCPT TO, suppressions, recipient sets) use
// ParseEnvelope, a strict RFC 5321 addr-spec that permits SMTPUTF8. Header
// mailboxes (From, To, Cc, Bcc, template senders) use ParseMailbox or
// ParseAddressList, which also accept an optional display name.
//
// Canonical and CanonicalAddress apply raven's provider profiles so addresses
// that a provider treats as the same mailbox compare equal. This is what makes
// Corbie suppressions provider-aware: a Gmail suppression covers dot variants,
// subaddress tags, and the googlemail.com alias.
package mailaddr

import (
	"errors"
	"mime"
	"strings"

	ravenmail "github.com/synqronlabs/raven/mail"
	"github.com/synqronlabs/raven/mail/provider"
)

// MaxStoredLength matches the VARCHAR(255) mailbox columns in the schema.
// RFC 5321 itself caps a complete address at 254 octets, which ParseAddrSpec
// enforces.
const MaxStoredLength = 255

// ErrDisplayName is returned when an envelope address carries a display name.
var ErrDisplayName = errors.New("address must be a plain mailbox")

// ParseEnvelope parses an SMTP envelope address: a bare RFC 5321 addr-spec,
// optionally wrapped in angle brackets. A display name is rejected because the
// SMTP envelope has no place for one. Non-ASCII local parts are permitted so
// that SMTPUTF8 addresses survive processing.
func ParseEnvelope(raw string) (ravenmail.MailboxAddress, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) >= 2 && trimmed[0] == '<' && trimmed[len(trimmed)-1] == '>' {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	mailbox, err := ravenmail.ParseAddrSpec(trimmed, true)
	if err != nil {
		if header, headerErr := ravenmail.ParseAddress(trimmed); headerErr == nil && strings.TrimSpace(header.DisplayName) != "" {
			return ravenmail.MailboxAddress{}, ErrDisplayName
		}
		return ravenmail.MailboxAddress{}, err
	}
	return mailbox, nil
}

// ParseMailbox parses an RFC 5322 mailbox, including an optional display name.
func ParseMailbox(raw string) (ravenmail.MailboxAddress, error) {
	return ravenmail.ParseAddress(strings.TrimSpace(raw))
}

// ParseAddressList parses an RFC 5322 address list.
func ParseAddressList(raw string) ([]ravenmail.MailboxAddress, error) {
	return ravenmail.ParseAddressList(strings.TrimSpace(raw))
}

// Format renders a mailbox in header form. A display name is quoted or RFC 2047
// encoded when needed; without one the result is the bare addr-spec.
func Format(mailbox ravenmail.MailboxAddress) string {
	displayName := strings.TrimSpace(mailbox.DisplayName)
	if displayName == "" {
		return mailbox.String()
	}
	return formatDisplayName(displayName) + " <" + mailbox.String() + ">"
}

func formatDisplayName(name string) string {
	if hasNonASCII(name) {
		return mime.QEncoding.Encode("utf-8", name)
	}
	if strings.ContainsAny(name, `"(),.:;<>@[\]`) {
		return `"` + strings.ReplaceAll(name, `"`, `\"`) + `"`
	}
	return name
}

func hasNonASCII(value string) bool {
	for i := range len(value) {
		if value[i] > 127 {
			return true
		}
	}
	return false
}

// Canonical returns the provider-canonical form of a mailbox: the domain is
// lowercased and alias-resolved, the local-part is lowercased, and provider
// rules drop dot or subaddress significance where the provider does. Unknown
// domains use the generic profile, which only case-folds.
func Canonical(mailbox ravenmail.MailboxAddress) ravenmail.MailboxAddress {
	profile, ok := provider.ByDomain(mailbox.Domain)
	if !ok {
		profile = provider.Default()
	}
	return profile.Canonical(mailbox)
}

// CanonicalString returns the provider-canonical form of a parsed mailbox.
func CanonicalString(mailbox ravenmail.MailboxAddress) string {
	canonical := Canonical(mailbox)
	return canonical.String()
}

// CanonicalAddress parses an envelope address and returns its provider-canonical
// form.
func CanonicalAddress(raw string) (string, error) {
	mailbox, err := ParseEnvelope(raw)
	if err != nil {
		return "", err
	}
	return CanonicalString(mailbox), nil
}

// NormalizeMailbox returns the lowercased addr-spec form of an envelope
// address. It is the stored form for suppressions and recipient-set members
// before provider canonicalization.
func NormalizeMailbox(raw string) (string, error) {
	mailbox, err := ParseEnvelope(raw)
	if err != nil {
		return "", err
	}
	normalized := strings.ToLower(strings.TrimSpace(mailbox.String()))
	if normalized == "" {
		return "", errors.New("mailbox is empty")
	}
	if len(normalized) > MaxStoredLength {
		return "", errors.New("mailbox exceeds the maximum stored address length")
	}
	return normalized, nil
}
