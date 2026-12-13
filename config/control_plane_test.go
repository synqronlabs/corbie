// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveControlPlaneSecretsResolvesRateLimitPassword(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"controlplane": map[string]any{
				"valkey": map[string]any{"password": "valkey-password"},
			},
		},
	}}
	resolved, err := ResolveControlPlaneSecrets(context.Background(), provider, ControlPlaneServiceName, ControlPlane{
		RateLimits: ControlPlaneRateLimits{
			Valkey: ControlPlaneRateLimitValkey{
				PasswordRef: SecretRef{Path: "services/{service}/valkey", Field: "password"},
			},
		},
	})
	require.NoError(t, err)
	assert.Equal(t, "valkey-password", resolved.RateLimits.Valkey.Password)
}

func TestResolveControlPlaneRateLimits_NormalizesValkeyConfig(t *testing.T) {
	resolved, err := ResolveControlPlaneRateLimits(ControlPlaneRateLimits{
		Enabled: true,
		Backend: " VALKEY ",
		Valkey: ControlPlaneRateLimitValkey{
			Addresses:             []string{" valkey-a:6379 ", "", "valkey-a:6379", " valkey-b:6379"},
			Username:              " limiter ",
			KeyPrefix:             " :corbie:test:control-plane: ",
			ConnectTimeoutSeconds: 7,
		},
	})
	require.NoError(t, err)

	assert.True(t, resolved.Enabled)
	assert.Equal(t, "valkey", resolved.Backend)
	assert.Equal(t, []string{"valkey-a:6379", "valkey-b:6379"}, resolved.Valkey.Addresses)
	assert.Equal(t, "limiter", resolved.Valkey.Username)
	assert.Equal(t, "corbie:test:control-plane", resolved.Valkey.KeyPrefix)
	assert.Equal(t, 7, resolved.Valkey.ConnectTimeoutSeconds)
}

func TestResolveControlPlaneRateLimits_RequiresValkey(t *testing.T) {
	_, err := ResolveControlPlaneRateLimits(ControlPlaneRateLimits{Backend: "memory"})
	require.Error(t, err)
	assert.ErrorContains(t, err, "must be valkey")
}

func TestResolveControlPlaneRequiresInboundSMTPHostname(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.dns.inbound_smtp_hostname")
}

func platformMailFixture() ControlPlanePlatformMail {
	return ControlPlanePlatformMail{
		Enabled:             true,
		FromAddress:         "Corbie <notify@example.test>",
		ReplyToAddress:      "support@example.test",
		SupportAddress:      "support@example.test",
		DashboardBaseURL:    "http://dashboard.example.test/",
		SiteBaseURL:         "http://site.example.test/",
		ConfirmationBaseURL: " http://dashboard.example.test/verify-forwarding-destination/ ",
		SMTP: ControlPlanePlatformMailSMTP{
			Host: " smtp.example.test ", EHLOHostname: " control.example.test ",
			UsernameRef: SecretRef{Path: "services/{service}/platform-mail-smtp", Field: "username"},
			PasswordRef: SecretRef{Path: "services/{service}/platform-mail-smtp", Field: "password"},
		},
	}
}

// TestResolveControlPlane_PlatformMailNeedsNoResolvedSecret covers the services that
// load the shared control-plane block but never send platform mail. They cannot read
// the submission secret and must not be required to hold one, so validation accepts
// the refs alone; the control plane turns a missing secret into a fatal transport
// error instead.
func TestResolveControlPlane_PlatformMailNeedsNoResolvedSecret(t *testing.T) {
	resolved, err := ResolveControlPlane("staging", ControlPlane{
		DNS:          ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		PlatformMail: platformMailFixture(),
	})
	require.NoError(t, err)
	assert.Empty(t, resolved.PlatformMail.SMTP.Username)
	assert.Empty(t, resolved.PlatformMail.SMTP.Password)
	assert.Equal(t, "services/{service}/platform-mail-smtp", resolved.PlatformMail.SMTP.UsernameRef.Path)
}

func TestResolveControlPlane_ValidatesPlatformMail(t *testing.T) {
	resolved, err := ResolveControlPlane("development", ControlPlane{
		DNS:          ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		PlatformMail: platformMailFixture(),
	})
	require.NoError(t, err)
	mail := resolved.PlatformMail
	assert.Equal(t, "Corbie <notify@example.test>", mail.FromAddress)
	assert.Equal(t, "support@example.test", mail.ReplyToAddress)
	assert.Equal(t, "http://dashboard.example.test", mail.DashboardBaseURL)
	assert.Equal(t, "http://site.example.test", mail.SiteBaseURL)
	assert.Equal(t, "http://dashboard.example.test/verify-forwarding-destination", mail.ConfirmationBaseURL)
	assert.Equal(t, "smtp.example.test", mail.SMTP.Host)
	assert.Equal(t, "control.example.test", mail.SMTP.EHLOHostname)
	assert.Equal(t, 587, mail.SMTP.Port)
	assert.Equal(t, "starttls_required", mail.SMTP.TLSMode)
	assert.Equal(t, 10, mail.SMTP.ConnectTimeoutSeconds)
	assert.Equal(t, 30, mail.SMTP.ReadTimeoutSeconds)
	assert.Equal(t, 30, mail.SMTP.WriteTimeoutSeconds)
}

func TestResolveControlPlane_AcceptsImplicitTLS(t *testing.T) {
	mail := platformMailFixture()
	mail.SMTP.TLSMode = "implicit_tls"
	mail.SMTP.Port = 465
	resolved, err := ResolveControlPlane("development", ControlPlane{
		DNS:          ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		PlatformMail: mail,
	})
	require.NoError(t, err)
	assert.Equal(t, "implicit_tls", resolved.PlatformMail.SMTP.TLSMode)
	assert.Equal(t, 465, resolved.PlatformMail.SMTP.Port)
}

func TestResolveControlPlane_RejectsIncompletePlatformMail(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		mutate  func(*ControlPlanePlatformMail)
		wantErr string
	}{
		{"missing reply-to", func(c *ControlPlanePlatformMail) { c.ReplyToAddress = "" }, "reply_to_address"},
		{"missing support", func(c *ControlPlanePlatformMail) { c.SupportAddress = "" }, "support_address"},
		{"missing from", func(c *ControlPlanePlatformMail) { c.FromAddress = "" }, "from_address"},
		{"missing dashboard", func(c *ControlPlanePlatformMail) { c.DashboardBaseURL = "" }, "dashboard_base_url"},
		{"missing site", func(c *ControlPlanePlatformMail) { c.SiteBaseURL = "" }, "site_base_url"},
		{"missing confirmation", func(c *ControlPlanePlatformMail) { c.ConfirmationBaseURL = "" }, "confirmation_base_url"},
		{"missing smtp host", func(c *ControlPlanePlatformMail) { c.SMTP.Host = "" }, "smtp.host"},
		{"missing ehlo", func(c *ControlPlanePlatformMail) { c.SMTP.EHLOHostname = "" }, "smtp.ehlo_hostname"},
		{"missing username ref", func(c *ControlPlanePlatformMail) { c.SMTP.UsernameRef = SecretRef{} }, "username_ref"},
		{"missing password ref", func(c *ControlPlanePlatformMail) { c.SMTP.PasswordRef = SecretRef{} }, "password_ref"},
		{"bad tls mode", func(c *ControlPlanePlatformMail) { c.SMTP.TLSMode = "plaintext" }, "tls_mode"},
		{"confirmation fragment", func(c *ControlPlanePlatformMail) { c.ConfirmationBaseURL = "https://app.example.test/verify#existing" }, "must not contain"},
		{"dashboard query", func(c *ControlPlanePlatformMail) { c.DashboardBaseURL = "https://app.example.test/?a=1" }, "must not contain"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			mail := platformMailFixture()
			testCase.mutate(&mail)
			_, err := ResolveControlPlane("development", ControlPlane{
				DNS:          ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
				PlatformMail: mail,
			})
			require.Error(t, err)
			assert.ErrorContains(t, err, testCase.wantErr)
		})
	}
}

func TestResolveControlPlane_PlatformMailRequiresHTTPSInProduction(t *testing.T) {
	// The resolver is exercised directly: production control-plane settings carry
	// unrelated auth requirements that would mask the URL check under test.
	mail := platformMailFixture()
	mail.ConfirmationBaseURL = "https://app.example.test/verify-forwarding-destination"
	_, err := ResolveControlPlanePlatformMail("production", mail, ControlPlaneLegacyForwardingVerification{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "must use https in production")
}

func TestResolveControlPlane_RejectsRetiredForwardingVerificationSection(t *testing.T) {
	_, err := ResolveControlPlane("development", ControlPlane{
		DNS: ControlPlaneDNS{InboundSMTPHostname: "smtp.example.test", AuthorizedSendingSources: []string{"192.0.2.10"}},
		ForwardingVerification: ControlPlaneLegacyForwardingVerification{
			Enabled:             true,
			ConfirmationBaseURL: "https://app.example.test/verify-forwarding-destination",
		},
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "control_plane.forwarding_verification was renamed to control_plane.platform_mail")
}

func TestResolveControlPlane_PlatformMailDisabledSkipsValidation(t *testing.T) {
	resolved, err := ResolveControlPlanePlatformMail("production", ControlPlanePlatformMail{}, ControlPlaneLegacyForwardingVerification{})
	require.NoError(t, err)
	assert.False(t, resolved.Enabled)
	assert.Equal(t, 587, resolved.SMTP.Port)
	assert.Equal(t, "starttls_required", resolved.SMTP.TLSMode)
}

func TestNormalizeAuthorizedSendingSources(t *testing.T) {
	normalized, err := normalizeAuthorizedSendingSources([]string{
		" 92.4.74.156 ",
		"2001:4860:4860::8888",
		"11.0.0.0/24",
		"12.0.0.0/22",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{
		"92.4.74.156",
		"2001:4860:4860::8888",
		"11.0.0.0/24",
		"12.0.0.0/22",
	}, normalized)
}

func TestNormalizeAuthorizedSendingSourcesRejectsInvalidSets(t *testing.T) {
	tests := map[string][]string{
		"empty":           nil,
		"private":         {"10.0.0.1"},
		"unsupported":     {"11.0.0.0/23"},
		"non-canonical":   {"11.0.0.1/24"},
		"duplicate":       {"11.0.0.1", "11.0.0.1"},
		"overlap":         {"11.0.0.0/22", "11.0.1.0/24"},
		"covered address": {"11.0.0.0/24", "11.0.0.1"},
	}
	for name, sources := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := normalizeAuthorizedSendingSources(sources)
			require.Error(t, err)
		})
	}
}

func TestNormalizeAuthorizedSendingSourcesLimit(t *testing.T) {
	sources := make([]string, 0, 257)
	for i := range 256 {
		sources = append(sources, fmt.Sprintf("11.0.%d.1", i))
	}
	_, err := normalizeAuthorizedSendingSources(sources)
	require.NoError(t, err)

	sources = append(sources, "12.0.0.1")
	_, err = normalizeAuthorizedSendingSources(sources)
	require.Error(t, err)
	assert.ErrorContains(t, err, "no more than 256")
}

// Sibling services load the same shared config, so the platform mail credentials must be read
// only by the service that sends the queue, the scheduler: the path is per service and does not
// exist for anyone else.
func TestResolveControlPlaneSecretsResolvesPlatformMailOnlyForScheduler(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{
		"services": map[string]any{
			"scheduler": map[string]any{
				"platform_mail": map[string]any{"password": "smtp-password"},
			},
		},
	}}
	cfg := ControlPlane{PlatformMail: ControlPlanePlatformMail{
		Enabled: true,
		SMTP: ControlPlanePlatformMailSMTP{
			PasswordRef: SecretRef{Path: "services/{service}/platform_mail", Field: "password"},
		},
	}}

	resolved, err := ResolveControlPlaneSecrets(context.Background(), provider, ControlPlaneServiceName, cfg)
	require.NoError(t, err)
	assert.Empty(t, resolved.PlatformMail.SMTP.Password)

	resolved, err = ResolveControlPlaneSecrets(context.Background(), provider, SchedulerServiceName, cfg)
	require.NoError(t, err)
	assert.Equal(t, "smtp-password", resolved.PlatformMail.SMTP.Password)
}
