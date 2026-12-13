// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/valkey-io/valkey-go"
	"github.com/zitadel/oidc/v3/pkg/op"

	"corbie.sh/config"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/apitoken"
	"corbie.sh/controlplane/invite"
	"corbie.sh/controlplane/me"
	"corbie.sh/controlplane/member"
	"corbie.sh/controlplane/passkey"
	"corbie.sh/controlplane/server"
	"corbie.sh/identity"
	"corbie.sh/identity/signin"
	"corbie.sh/ratelimit"
	db "corbie.sh/store/postgres/gen"
)

// signInKeyPrefix names sign-in's keys in Valkey, under the configured key prefix.
const signInKeyPrefix = "signin:"

// valkeyConnectTimeout bounds connecting to Valkey when the configuration names no timeout.
const valkeyConnectTimeout = 5 * time.Second

// openIdentity builds sign-in, sessions, the identity resources, and the security handler, and
// sets them on opts. Sign-in keeps its state in the Valkey that rate limiting configures.
func (a *controlPlaneApp) openIdentity(cfg config.ControlPlaneIdentity, platformMail config.ControlPlanePlatformMail, store config.ControlPlaneRateLimitValkey, opts *server.Options, crypto op.Crypto) error {
	var err error
	if a.valkey, err = openValkey(store); err != nil {
		return err
	}
	queries := db.New(a.pool)
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return err
	}
	sessions, err := identity.NewSessions(queries, tx, cfg.Sessions.Absolute(), cfg.Sessions.Idle(), nil)
	if err != nil {
		return err
	}
	if opts.SignIn, err = a.openSignIn(cfg, store.KeyPrefix, tx, sessions); err != nil {
		return err
	}
	if opts.Passkeys, err = a.openPasskeys(cfg, store.KeyPrefix, queries, tx, opts.SignIn); err != nil {
		return err
	}
	if opts.Members, err = member.NewService(member.Options{Store: queries, Tx: tx}); err != nil {
		return err
	}
	if opts.Invites, err = invite.NewService(invite.Options{Store: queries, Tx: tx}); err != nil {
		return err
	}
	if opts.APITokens, err = apitoken.NewService(apitoken.Options{Store: queries, Tx: tx}); err != nil {
		return err
	}
	if opts.Me, err = me.NewService(me.Options{Store: queries, Tx: tx, Linker: opts.SignIn, Mail: me.MailSettings{
		Enabled:          platformMail.Enabled,
		SupportAddress:   platformMail.SupportAddress,
		SiteBaseURL:      platformMail.SiteBaseURL,
		DashboardBaseURL: platformMail.DashboardBaseURL,
	}}); err != nil {
		return err
	}
	var apps *identity.AppTokens
	if crypto != nil {
		if apps, err = identity.NewAppTokens(queries, crypto, nil); err != nil {
			return err
		}
	}
	opts.Security, err = api.NewAuthorizer(sessions, apps, queries, a.logger, nil)
	return err
}

// openSignIn builds the sign-in flow over the configured providers.
func (a *controlPlaneApp) openSignIn(cfg config.ControlPlaneIdentity, keyPrefix string, tx api.TxRunner, sessions *identity.Sessions) (*signin.Flow, error) {
	store, err := signin.NewValkeyStore(a.valkey, strings.Trim(keyPrefix, ":")+":"+signInKeyPrefix)
	if err != nil {
		return nil, err
	}
	accounts, err := signin.NewAccounts(tx, signin.SignUp{
		Open:    cfg.SignUp.Mode == config.SignUpOpen,
		Domains: cfg.SignUp.Domains,
	})
	if err != nil {
		return nil, err
	}
	providers := make([]signin.Provider, len(cfg.Providers))
	for i, p := range cfg.Providers {
		providerCfg := signin.ProviderConfig{
			ID: p.ID, Kind: p.Kind, DisplayName: p.DisplayName, Issuer: p.Issuer,
			IssuerTemplate: p.IssuerTemplate, ClientID: p.ClientID,
			ClientSecret: p.ClientSecret, Scopes: p.Scopes,
			RedirectURI: cfg.PublicURL + "/v1/auth/providers/" + p.ID + "/callback",
		}
		if p.Kind == "github" {
			providers[i] = signin.NewGitHub(providerCfg)
		} else {
			providers[i] = signin.NewOIDC(providerCfg)
		}
	}
	return signin.NewFlow(providers, cfg.DashboardURLs, store, accounts, sessions, a.logger)
}

// openPasskeys builds the WebAuthn relying party and the passkey service. Empty configuration
// disables passkeys; the API operations then answer 503.
func (a *controlPlaneApp) openPasskeys(cfg config.ControlPlaneIdentity, keyPrefix string, queries *db.Queries, tx api.TxRunner, codes *signin.Flow) (*passkey.Service, error) {
	if cfg.WebAuthn.RPID == "" {
		return nil, nil
	}
	party, err := webauthn.New(&webauthn.Config{
		RPID:                  cfg.WebAuthn.RPID,
		RPDisplayName:         cfg.WebAuthn.RPName,
		RPOrigins:             dashboardOrigins(cfg.DashboardURLs),
		AttestationPreference: protocol.PreferNoAttestation,
		AuthenticatorSelection: protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		},
	})
	if err != nil {
		return nil, fmt.Errorf("passkeys: %w", err)
	}
	store, err := signin.NewValkeyStore(a.valkey, strings.Trim(keyPrefix, ":")+":"+signInKeyPrefix)
	if err != nil {
		return nil, err
	}
	return passkey.NewService(passkey.Options{
		WebAuthn: party, Store: store, Queries: queries, Tx: tx, Codes: codes, RPID: cfg.WebAuthn.RPID,
	})
}

// dashboardOrigins are the unique origins of the configured dashboard URLs, which WebAuthn accepts
// as ceremony origins.
func dashboardOrigins(urls []string) []string {
	seen := make(map[string]bool, len(urls))
	origins := make([]string, 0, len(urls))
	for _, raw := range urls {
		u, err := url.Parse(raw)
		if err != nil {
			continue
		}
		origin := u.Scheme + "://" + u.Host
		if !seen[origin] {
			seen[origin] = true
			origins = append(origins, origin)
		}
	}
	return origins
}

// openValkey connects to the Valkey that rate limiting configures.
func openValkey(cfg config.ControlPlaneRateLimitValkey) (valkey.Client, error) {
	tlsCfg, err := ratelimit.ValkeyTLSConfig(cfg.TLSCAFile, cfg.TLSServerName)
	if err != nil {
		return nil, fmt.Errorf("valkey tls: %w", err)
	}
	timeout := time.Duration(cfg.ConnectTimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = valkeyConnectTimeout
	}
	client, err := valkey.NewClient(valkey.ClientOption{
		InitAddress: cfg.Addresses, Username: strings.TrimSpace(cfg.Username), Password: cfg.Password,
		SelectDB: cfg.DB, ClientName: "corbie-signin", Dialer: net.Dialer{Timeout: timeout},
		DisableCache: true, TLSConfig: tlsCfg,
	})
	if err != nil {
		return nil, fmt.Errorf("connect to valkey: %w", err)
	}
	return client, nil
}

// pingValkey is the Valkey readiness check.
func (a *controlPlaneApp) pingValkey(ctx context.Context) error {
	return a.valkey.Do(ctx, a.valkey.B().Ping().Build()).Error()
}
