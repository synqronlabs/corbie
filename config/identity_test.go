// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validIdentity() ControlPlaneIdentity {
	return ControlPlaneIdentity{
		PublicURL:     "https://api.example.com/",
		DashboardURLs: []string{"https://app.example.com/auth/callback"},
		Providers: []ControlPlaneIdentityProvider{
			{ID: "google", Kind: "oidc", Issuer: "https://accounts.google.com", ClientID: "c", ClientSecretRef: SecretRef{Path: "services/{service}/oidc/google", Field: "secret"}},
			{ID: "github", Kind: "github", DisplayName: "GitHub", ClientID: "c", ClientSecretRef: SecretRef{Path: "services/{service}/oidc/github", Field: "secret"}},
		},
	}
}

func TestResolveControlPlaneIdentity(t *testing.T) {
	resolved, err := ResolveControlPlaneIdentity("production", validIdentity())
	require.NoError(t, err)
	assert.Equal(t, "https://api.example.com", resolved.PublicURL)
	assert.Equal(t, "google", resolved.Providers[0].DisplayName, "the display name defaults to the ID")
	assert.Equal(t, 720*time.Hour, ControlPlaneIdentitySessions{AbsoluteHours: 720}.Absolute())

	cases := map[string]func(*ControlPlaneIdentity){
		"no public URL":       func(c *ControlPlaneIdentity) { c.PublicURL = "" },
		"plain HTTP":          func(c *ControlPlaneIdentity) { c.DashboardURLs = []string{"http://app.example.com/"} },
		"no dashboard":        func(c *ControlPlaneIdentity) { c.DashboardURLs = nil },
		"no provider":         func(c *ControlPlaneIdentity) { c.Providers = nil },
		"repeated provider":   func(c *ControlPlaneIdentity) { c.Providers[1].ID = "google" },
		"unknown kind":        func(c *ControlPlaneIdentity) { c.Providers[0].Kind = "saml" },
		"OIDC without issuer": func(c *ControlPlaneIdentity) { c.Providers[0].Issuer = "" },
		"no client secret":    func(c *ControlPlaneIdentity) { c.Providers[0].ClientSecretRef = SecretRef{} },
		"bad ID":              func(c *ControlPlaneIdentity) { c.Providers[0].ID = "Google!" },
		"negative session":    func(c *ControlPlaneIdentity) { c.Sessions.IdleHours = -1 },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validIdentity()
			change(&cfg)
			_, err := ResolveControlPlaneIdentity("production", cfg)
			require.Error(t, err)
		})
	}
	dev := validIdentity()
	dev.PublicURL = "http://localhost:8080"
	_, err = ResolveControlPlaneIdentity("development", dev)
	require.NoError(t, err, "development may use plain HTTP")
}

func TestResolveControlPlaneIdentityWebAuthn(t *testing.T) {
	cfg := validIdentity()
	cfg.WebAuthn = ControlPlaneIdentityWebAuthn{RPID: "Example.COM"}
	resolved, err := ResolveControlPlaneIdentity("production", cfg)
	require.NoError(t, err)
	assert.Equal(t, "example.com", resolved.WebAuthn.RPID)
	assert.Equal(t, "Corbie", resolved.WebAuthn.RPName, "the display name defaults")

	cfg = validIdentity()
	cfg.WebAuthn = ControlPlaneIdentityWebAuthn{RPID: "example.com"}
	_, err = ResolveControlPlaneIdentity("production", cfg)
	require.NoError(t, err)

	cfg = validIdentity()
	cfg.WebAuthn = ControlPlaneIdentityWebAuthn{RPID: "other.example"}
	_, err = ResolveControlPlaneIdentity("production", cfg)
	require.ErrorContains(t, err, "not a registrable suffix")

	cfg = validIdentity()
	cfg.WebAuthn = ControlPlaneIdentityWebAuthn{RPID: "https://example.com"}
	_, err = ResolveControlPlaneIdentity("production", cfg)
	require.Error(t, err)

	cfg = validIdentity()
	cfg.WebAuthn = ControlPlaneIdentityWebAuthn{RPID: "co.uk"}
	cfg.DashboardURLs = []string{"https://app.co.uk/auth/callback"}
	_, err = ResolveControlPlaneIdentity("production", cfg)
	require.ErrorContains(t, err, "public suffix")

	cfg = validIdentity()
	cfg.WebAuthn = ControlPlaneIdentityWebAuthn{RPName: "Corbie"}
	_, err = ResolveControlPlaneIdentity("production", cfg)
	require.ErrorContains(t, err, "rp_id")

	dev := validIdentity()
	dev.PublicURL = "http://localhost:8080"
	dev.DashboardURLs = []string{"http://localhost:3000/auth/callback"}
	dev.WebAuthn = ControlPlaneIdentityWebAuthn{RPID: "localhost"}
	_, err = ResolveControlPlaneIdentity("development", dev)
	require.NoError(t, err, "development may use localhost")

	local := validIdentity()
	local.DashboardURLs = []string{"https://app.corbie.localhost:8443/auth/callback"}
	local.WebAuthn = ControlPlaneIdentityWebAuthn{RPID: "corbie.localhost"}
	_, err = ResolveControlPlaneIdentity("production", local)
	require.NoError(t, err, "the local overlay's corbie.localhost is registrable")
}

func TestResolveControlPlaneIdentityIssuerTemplate(t *testing.T) {
	cfg := validIdentity()
	cfg.Providers[0].IssuerTemplate = "https://login.microsoftonline.com/{tenantid}/v2.0"
	resolved, err := ResolveControlPlaneIdentity("production", cfg)
	require.NoError(t, err)
	assert.Equal(t, "https://login.microsoftonline.com/{tenantid}/v2.0", resolved.Providers[0].IssuerTemplate)

	for name, template := range map[string]string{
		"no placeholder":   "https://login.microsoftonline.com/common/v2.0",
		"two placeholders": "https://login.microsoftonline.com/{tenantid}/{tenantid}",
		"in the host":      "https://{tenantid}.example.com/v2.0",
		"partial segment":  "https://login.microsoftonline.com/tenant-{tenantid}/v2.0",
		"in the query":     "https://login.microsoftonline.com/v2.0?tenant={tenantid}",
		"relative":         "/{tenantid}/v2.0",
	} {
		t.Run(name, func(t *testing.T) {
			cfg := validIdentity()
			cfg.Providers[0].IssuerTemplate = template
			_, err := ResolveControlPlaneIdentity("production", cfg)
			require.Error(t, err)
		})
	}

	cfg = validIdentity()
	cfg.Providers[0].IssuerTemplate = "http://login.microsoftonline.com/{tenantid}/v2.0"
	_, err = ResolveControlPlaneIdentity("production", cfg)
	require.ErrorContains(t, err, "https")

	cfg = validIdentity()
	cfg.Providers[1].IssuerTemplate = "https://github.com/{tenantid}"
	_, err = ResolveControlPlaneIdentity("production", cfg)
	require.ErrorContains(t, err, "not used for github")
}

func TestResolveControlPlaneIdentitySecretsReadsEachProvider(t *testing.T) {
	provider := &LocalSecretProvider{data: map[string]any{"services": map[string]any{"controlplane": map[string]any{
		"oidc": map[string]any{"google": map[string]any{"secret": "g"}, "github": map[string]any{"secret": "h"}},
	}}}}
	resolved, err := ResolveControlPlaneIdentitySecrets(context.Background(), provider, ControlPlaneServiceName, validIdentity())
	require.NoError(t, err)
	assert.Equal(t, "g", resolved.Providers[0].ClientSecret)
	assert.Equal(t, "h", resolved.Providers[1].ClientSecret)
}

func TestLoadReadsTheIdentitySection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte(`
env: development
control_plane:
  identity:
    public_url: http://localhost:8080
    dashboard_urls: [http://localhost:3000/auth/callback]
    sessions: {absolute_hours: 24, idle_hours: 2}
    sign_up: {mode: domains, domains: [example.com]}
    providers:
      - id: dex
        kind: oidc
        display_name: Dex
        issuer: http://dex:5556/dex
        client_id: corbie
        client_secret_ref: {path: "services/{service}/oidc/dex", field: secret}
        scopes: [openid, email]
`), 0o600))
	t.Setenv("APP_CONFIG_FILE", path)
	cfg, err := Load(context.Background(), "")
	require.NoError(t, err)
	identity := cfg.ControlPlane.Identity
	require.Len(t, identity.Providers, 1)
	assert.Equal(t, "dex", identity.Providers[0].ID)
	assert.Equal(t, "secret", identity.Providers[0].ClientSecretRef.Field)
	assert.Equal(t, []string{"openid", "email"}, identity.Providers[0].Scopes)
	assert.Equal(t, 2*time.Hour, identity.Sessions.Idle())
	assert.Equal(t, ControlPlaneIdentitySignUp{Mode: "domains", Domains: []string{"example.com"}}, identity.SignUp)
}

func TestResolveControlPlaneIdentitySignUp(t *testing.T) {
	resolved, err := ResolveControlPlaneIdentity("production", validIdentity())
	require.NoError(t, err)
	assert.Equal(t, SignUpInvite, resolved.SignUp.Mode, "sign-up defaults to invite only")

	open := validIdentity()
	open.SignUp = ControlPlaneIdentitySignUp{Mode: " Open "}
	resolved, err = ResolveControlPlaneIdentity("production", open)
	require.NoError(t, err)
	assert.Equal(t, SignUpOpen, resolved.SignUp.Mode)

	domains := validIdentity()
	domains.SignUp = ControlPlaneIdentitySignUp{Mode: "domains", Domains: []string{" Example.COM ", "corbie.sh"}}
	resolved, err = ResolveControlPlaneIdentity("production", domains)
	require.NoError(t, err)
	assert.Equal(t, []string{"example.com", "corbie.sh"}, resolved.SignUp.Domains)

	cases := map[string]ControlPlaneIdentitySignUp{
		"unknown mode":            {Mode: "anyone"},
		"domains without any":     {Mode: "domains"},
		"domains in another mode": {Mode: "invite", Domains: []string{"example.com"}},
		"an address, not domain":  {Mode: "domains", Domains: []string{"ops@example.com"}},
		"a wildcard":              {Mode: "domains", Domains: []string{"*.example.com"}},
		"a single label":          {Mode: "domains", Domains: []string{"localhost"}},
		"an empty domain":         {Mode: "domains", Domains: []string{" "}},
	}
	for name, signUp := range cases {
		t.Run(name, func(t *testing.T) {
			cfg := validIdentity()
			cfg.SignUp = signUp
			_, err := ResolveControlPlaneIdentity("production", cfg)
			require.Error(t, err)
		})
	}
}
