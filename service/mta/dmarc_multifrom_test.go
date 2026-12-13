// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	ravendns "github.com/synqronlabs/raven/dns"
	"github.com/synqronlabs/raven/mail"
)

// RFC 7489 section 6.6.1: a From header with several addresses is checked against every From
// domain, so a spoofed first address cannot escape its domain's policy behind a passing second one.
func TestDMARCChecksEveryDomainOfAMultiAddressFrom(t *testing.T) {
	verifier := newAuthenticationVerifier(ravendns.MockResolver{
		A: map[string][]string{"mail.evil.test.": {"203.0.113.4"}},
		TXT: map[string][]string{
			"evil.test.":          {"v=spf1 ip4:203.0.113.4 -all"},
			"_dmarc.evil.test.":   {"v=DMARC1; p=none"},
			"_dmarc.yourco.test.": {"v=DMARC1; p=reject"},
		},
	})
	from := "ceo@yourco.test, x@evil.test"
	auth := verifier.Verify(context.Background(),
		authenticationVerifierInput{
			MailFrom: "x@evil.test", EHLOName: "mail.evil.test",
			RemoteAddr: "203.0.113.4:25", LocalAddr: "192.0.2.10:25", LocalHostname: "mx.example.test",
		},
		mail.Headers{{Name: "From", Value: from}, {Name: "Sender", Value: "x@evil.test"}},
		testRawMessageSource(t, []byte("From: "+from+"\r\nSender: x@evil.test\r\n\r\nhi")),
	)

	assert.Equal(t, "fail", auth.DMARC.Status)
	assert.Equal(t, "yourco.test", auth.DMARC.Domain)
	assert.True(t, auth.DMARC.Reject)
	assert.True(t, auth.DMARC.Applied)
	assert.Equal(t, "reject", auth.DMARC.Policy)
}

func TestDMARCPassesAMultiAddressFromOnlyWhenEveryDomainPasses(t *testing.T) {
	verifier := newAuthenticationVerifier(ravendns.MockResolver{
		A: map[string][]string{"mail.example.test.": {"203.0.113.4"}},
		TXT: map[string][]string{
			"example.test.":        {"v=spf1 ip4:203.0.113.4 -all"},
			"_dmarc.example.test.": {"v=DMARC1; p=reject"},
		},
	})
	from := "a@example.test, b@example.test"
	auth := verifier.Verify(context.Background(),
		authenticationVerifierInput{
			MailFrom: "a@example.test", EHLOName: "mail.example.test",
			RemoteAddr: "203.0.113.4:25", LocalAddr: "192.0.2.10:25", LocalHostname: "mx.example.test",
		},
		mail.Headers{{Name: "From", Value: from}, {Name: "Sender", Value: "a@example.test"}},
		testRawMessageSource(t, []byte("From: "+from+"\r\nSender: a@example.test\r\n\r\nhi")),
	)

	assert.Equal(t, "pass", auth.DMARC.Status)
	assert.Equal(t, "example.test", auth.DMARC.Domain)
	assert.True(t, auth.DMARC.Applied)
}
