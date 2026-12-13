// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"strings"

	"corbie.sh/mail/mailaddr"
)

// HashLogValue returns a stable non-reversible identifier for log correlation.
func HashLogValue(value string) string {
	normalized := strings.ToLower(strings.TrimSpace(value))
	if normalized == "" {
		return ""
	}

	sum := sha256.Sum256([]byte(normalized))
	return "sha256:" + hex.EncodeToString(sum[:8])
}

// MailboxDomain extracts the mailbox domain for lower-cardinality logging.
func MailboxDomain(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}

	if parsed, err := mailaddr.ParseMailbox(trimmed); err == nil {
		if domain := mailboxDomainFromAddress(parsed.String()); domain != "" {
			return domain
		}
	}
	return mailboxDomainFromAddress(trimmed)
}

// HostFromAddr strips the port from an IP:port address when possible.
func HostFromAddr(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}

	host, _, err := net.SplitHostPort(trimmed)
	if err == nil {
		return host
	}
	return trimmed
}

// AppendHashedField appends a stable hash field when the source value is set.
func AppendHashedField(fields []any, key, value string) []any {
	if hashed := HashLogValue(value); hashed != "" {
		fields = append(fields, key, hashed)
	}
	return fields
}

// AppendMailboxFields appends hashed mailbox identity plus its domain.
func AppendMailboxFields(fields []any, prefix, mailbox string) []any {
	fields = AppendHashedField(fields, prefix+"_hash", mailbox)
	if domain := MailboxDomain(mailbox); domain != "" {
		fields = append(fields, prefix+"_domain", domain)
	}
	return fields
}

func mailboxDomainFromAddress(value string) string {
	at := strings.LastIndex(strings.TrimSpace(value), "@")
	if at < 0 || at+1 >= len(value) {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(value[at+1:]))
}
