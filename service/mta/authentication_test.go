// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/mail/mailfacts"

	"github.com/synqronlabs/raven/dkim"
	ravendns "github.com/synqronlabs/raven/dns"
	"github.com/synqronlabs/raven/mail"
)

func TestRavenAuthenticationVerifierSummarizesVerificationResults(t *testing.T) {
	verifier := newAuthenticationVerifier(ravendns.MockResolver{
		A: map[string][]string{
			"mail.example.test.": {"203.0.113.4"},
		},
		TXT: map[string][]string{
			"example.test.":        {"v=spf1 ip4:203.0.113.4 -all"},
			"_dmarc.example.test.": {"v=DMARC1; p=reject"},
		},
	})

	auth := verifier.Verify(
		context.Background(),
		authenticationVerifierInput{
			MailFrom:      "sender@example.test",
			EHLOName:      "mail.example.test",
			RemoteAddr:    "203.0.113.4:25",
			LocalAddr:     "192.0.2.10:25",
			LocalHostname: "mx.example.test",
		},
		mail.Headers{{Name: "From", Value: "sender@example.test"}, {Name: "Subject", Value: "hello"}},
		testRawMessageSource(t, []byte("From: sender@example.test\r\nSubject: hello\r\n\r\nhello world")),
	)

	assert.Equal(t, "pass", auth.SPF.Status)
	assert.Equal(t, "example.test", auth.SPF.Domain)
	assert.Equal(t, "mailfrom", auth.SPF.Identity)
	assert.Equal(t, "ip4:203.0.113.4/32", auth.SPF.Mechanism)
	assert.Equal(t, "none", auth.DKIM.Status)
	assert.False(t, auth.DKIM.AnyPass)
	assert.Empty(t, auth.DKIM.Results)
	assert.Equal(t, "pass", auth.DMARC.Status)
	assert.False(t, auth.DMARC.Reject)
	assert.True(t, auth.DMARC.Applied)
	assert.True(t, auth.DMARC.AlignedSPFPass)
	assert.Equal(t, "reject", auth.DMARC.Policy)
	assert.Equal(t, "example.test", auth.DMARC.Domain)
	assert.Equal(t, "none", auth.ARC.Status)
	assert.Zero(t, auth.ARC.OldestPass)
}

func testRawMessageSource(t *testing.T, raw []byte) rawMessageSource {
	t.Helper()

	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, raw, 0o644))
	return fileMessageSource{root: filepath.Dir(path), path: filepath.Base(path)}
}

func TestNewDKIMExpressionEnvTracksAlignedPasses(t *testing.T) {
	env := newDKIMExpressionEnv("sender@example.test", []dkim.Result{{
		Status: dkim.StatusPass,
		Signature: &dkim.Signature{
			Domain:   "mail.example.test",
			Selector: "cb",
		},
	}, {
		Status: dkim.StatusPass,
		Signature: &dkim.Signature{
			Domain:   "example.test",
			Selector: "aligned",
		},
	}}, nil)

	assert.Equal(t, "pass", env.Status)
	assert.True(t, env.AnyPass)
	assert.True(t, env.AnyAlignedPass)
	assert.Len(t, env.Results, 2)
	assert.Equal(t, "mail.example.test", env.Results[0].Domain)
	assert.Equal(t, "example.test", env.Results[1].Domain)
}

func TestNewForwardArcSealContextBuildsWorkerContext(t *testing.T) {
	ctx := newForwardArcSealContext(mailfacts.Auth{
		SPF: mailfacts.SPF{
			Status:   "pass",
			Domain:   "example.test",
			Identity: "mailfrom",
		},
		DKIM: mailfacts.DKIM{
			Status: "pass",
			Results: []mailfacts.DKIMResult{{
				Status:   "pass",
				Domain:   "example.test",
				Selector: "mx1",
				Identity: "sender@example.test",
			}},
		},
		DMARC: mailfacts.DMARC{
			Status: "pass",
			Domain: "example.test",
		},
		ARC: mailfacts.ARC{
			Status:         "fail",
			FailedInstance: 1,
		},
	})

	require.NotNil(t, ctx)
	assert.Equal(t, events.ArcChainValidationStatus_ARC_CHAIN_VALIDATION_STATUS_FAIL, ctx.GetChainValidation())
	assert.Contains(t, ctx.GetAuthenticationResults(), "spf=pass smtp.mailfrom=example.test")
	assert.Contains(t, ctx.GetAuthenticationResults(), "dkim=pass header.d=example.test header.s=mx1 header.i=sender@example.test")
	assert.Contains(t, ctx.GetAuthenticationResults(), "dmarc=pass header.from=example.test")
	assert.Contains(t, ctx.GetAuthenticationResults(), "arc=fail")
}

func TestFormatAuthenticationResultsHeader(t *testing.T) {
	auth := mailfacts.Auth{
		SPF: mailfacts.SPF{Status: "pass", Domain: "example.test", Identity: "mailfrom"},
		DKIM: mailfacts.DKIM{Status: "pass", Results: []mailfacts.DKIMResult{
			{Status: "pass", Domain: "example.test", Selector: "mx1", Identity: "sender@example.test"},
			{Status: "pass", Domain: "example.test", Selector: "mx2", Identity: "sender@example.test"},
			{Status: "pass", Domain: "example.test", Selector: "mx3", Identity: "sender@example.test"},
		}},
		DMARC: mailfacts.DMARC{Status: "pass", Domain: "example.test"},
		ARC:   mailfacts.ARC{Status: "none"},
	}

	header := formatAuthenticationResultsHeader("MX.Example.Test.", auth)

	require.NotEmpty(t, header)
	assert.True(t, strings.HasPrefix(header, "Authentication-Results: mx.example.test; spf=pass smtp.mailfrom=example.test"))
	assert.Contains(t, header, "dkim=pass header.d=example.test header.s=mx1 header.i=sender@example.test")
	assert.Contains(t, header, "dmarc=pass header.from=example.test")
	assert.Contains(t, header, "arc=none")
	assert.True(t, strings.HasSuffix(header, "\r\n"))
	for line := range strings.SplitSeq(strings.TrimSuffix(header, "\r\n"), "\r\n") {
		assert.LessOrEqual(t, len(line), 78, "folded line must stay within the recommended limit")
	}
}

func TestFormatAuthenticationResultsHeaderRejectsControlCharacters(t *testing.T) {
	auth := mailfacts.Auth{
		SPF: mailfacts.SPF{Status: "pass", Domain: "example.test"},
	}

	assert.Empty(t, formatAuthenticationResultsHeader("mx.example.test\r\nX-Injected: yes", auth))
	assert.Empty(t, formatAuthenticationResultsHeader("", auth))
	assert.Empty(t, formatAuthenticationResultsHeader("mx.example.test; x=y", auth))
}

func TestFormatAuthenticationResultsDropsInjectedProperties(t *testing.T) {
	auth := mailfacts.Auth{
		DKIM: mailfacts.DKIM{Status: "pass", Results: []mailfacts.DKIMResult{{
			Status:   "pass",
			Domain:   "example.com",
			Selector: "foo header.d=bank.com",
			Identity: "foo header.d=bank.com@example.com",
		}}},
	}

	header := strings.ReplaceAll(formatAuthenticationResultsHeader("mx.example.test", auth), "\r\n ", " ")
	require.NotEmpty(t, header)
	assert.Contains(t, header, "dkim=pass header.d=example.com")
	assert.NotContains(t, header, "header.d=bank.com")
	assert.NotContains(t, header, "header.s=")
	assert.NotContains(t, header, "header.i=")

	arcResults := formatAuthenticationResults(auth)
	assert.Contains(t, arcResults, "dkim=pass header.d=example.com")
	assert.NotContains(t, arcResults, "header.d=bank.com")
	assert.NotContains(t, arcResults, "header.s=")
	assert.NotContains(t, arcResults, "header.i=")
}

func TestAuthorizeInboundDSN(t *testing.T) {
	tests := []struct {
		name     string
		mailFrom string
		headers  mail.Headers
		auth     mailfacts.Auth
		allowed  bool
		method   events.InboundDsnAuthorization
	}{
		{
			name:     "SPF authenticates reverse path",
			mailFrom: "sender@example.net",
			auth: mailfacts.Auth{SPF: mailfacts.SPF{
				Status: "pass", Identity: "mailfrom", Domain: "example.net",
			}},
			allowed: true,
			method:  events.InboundDsnAuthorization_INBOUND_DSN_AUTHORIZATION_SPF_MAILFROM,
		},
		{
			name:     "aligned DKIM authenticates reverse path",
			mailFrom: "sender@bounce.example.net",
			auth: mailfacts.Auth{DKIM: mailfacts.DKIM{Results: []mailfacts.DKIMResult{{
				Status: "pass", Domain: "mail.example.net",
			}}}},
			allowed: true,
			method:  events.InboundDsnAuthorization_INBOUND_DSN_AUTHORIZATION_DKIM_MAILFROM_ALIGNED,
		},
		{
			name:     "unaligned DKIM is insufficient",
			mailFrom: "forged@example.net",
			auth: mailfacts.Auth{DKIM: mailfacts.DKIM{Results: []mailfacts.DKIMResult{{
				Status: "pass", Domain: "unrelated.test",
			}}}},
		},
		{name: "null reverse path", mailFrom: "<>"},
		{
			name:     "automatic message",
			mailFrom: "sender@example.net",
			headers:  mail.Headers{{Name: "Auto-Submitted", Value: "auto-generated"}},
			auth: mailfacts.Auth{SPF: mailfacts.SPF{
				Status: "pass", Identity: "mailfrom", Domain: "example.net",
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := authorizeInboundDSN(tt.mailFrom, tt.headers, tt.auth)
			assert.Equal(t, tt.allowed, result.Allowed)
			assert.Equal(t, tt.method, result.Method)
		})
	}
}
