// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedbacktoken

import (
	"strings"

	"corbie.sh/mail/mailaddr"
)

// DeliveryLocalPrefix marks bounce recipient local parts that carry a compact
// feedback delivery token for DSN/ARF correlation.
const DeliveryLocalPrefix = "b+"

// BounceAddress builds the RFC5321 reverse-path address used for DSN routing.
func BounceAddress(token, domain string) string {
	token = strings.TrimSpace(token)
	domain = strings.Trim(strings.ToLower(strings.TrimSpace(domain)), ".")
	if token == "" || domain == "" {
		return ""
	}
	return DeliveryLocalPrefix + token + "@bounces." + domain
}

// DeliveryTokenFromAddress extracts Corbie's compact feedback token from a
// bounce recipient address.
func DeliveryTokenFromAddress(address string) string {
	parsed, err := mailaddr.ParseEnvelope(address)
	if err != nil {
		return ""
	}
	local := strings.TrimSpace(parsed.LocalPart)
	if !strings.HasPrefix(strings.ToLower(local), DeliveryLocalPrefix) {
		return ""
	}
	return strings.TrimSpace(local[len(DeliveryLocalPrefix):])
}
