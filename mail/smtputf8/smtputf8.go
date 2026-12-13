// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package smtputf8 decides whether an accepted message needs the SMTPUTF8
// extension (RFC 6531) when it is relayed onward.
//
// The SMTPUTF8 parameter on MAIL FROM is a client assertion of capability, not
// a delivery requirement: a sender may set it even when the message is entirely
// ASCII, as the Go standard library's net/smtp does whenever a server advertises
// the extension. Promoting that assertion to a hard requirement makes such a
// message permanently undeliverable to any destination MX that does not offer
// SMTPUTF8. Only non-ASCII envelope addresses or non-ASCII header values
// actually require the extension end to end.
package smtputf8

import (
	"slices"

	ravenio "github.com/synqronlabs/raven/io"
)

// Requires reports whether a message needs the SMTPUTF8 extension on egress.
// It returns true when the envelope mail-from or any recipient contains
// non-ASCII text, or when the raw header block contains a non-ASCII byte.
//
// The message body is not inspected: 8-bit body content is governed by
// 8BITMIME (RFC 6152), not SMTPUTF8.
func Requires(mailFrom string, recipients []string, headerBlock []byte) bool {
	if ravenio.ContainsNonASCII(mailFrom) {
		return true
	}
	if slices.ContainsFunc(recipients, ravenio.ContainsNonASCII) {
		return true
	}
	return ravenio.ContainsNonASCII(string(headerBlock))
}
