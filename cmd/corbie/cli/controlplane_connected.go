// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"errors"
	"fmt"

	"github.com/zitadel/oidc/v3/pkg/op"

	"corbie.sh/config"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/connectedapp"
	"corbie.sh/controlplane/server"
	db "corbie.sh/store/postgres/gen"
)

// openConnectedApps builds the device-flow server, its resource, and the token
// encryption the security handler also uses to authenticate app access tokens.
// It returns nil crypto when the section is not configured, which leaves app
// tokens refused.
func (a *controlPlaneApp) openConnectedApps(cfg config.ControlPlaneConnectedApps, publicURL, env string, opts *server.Options) (op.Crypto, error) {
	if len(cfg.CryptoKey) != config.ConnectedAppsKeyBytes {
		return nil, errors.New("connected apps are not configured")
	}
	var key [config.ConnectedAppsKeyBytes]byte
	copy(key[:], cfg.CryptoKey)
	crypto := op.NewAES256GCMCrypto(key, cfg.CryptoKeyID)

	queries := db.New(a.pool)
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	storage, err := connectedapp.NewStorage(queries, nil)
	if err != nil {
		return nil, fmt.Errorf("build connected-app storage: %w", err)
	}
	provider, err := connectedapp.NewProvider(storage, connectedapp.ProviderConfig{
		Issuer:        publicURL,
		DashboardURL:  cfg.DashboardURL,
		CryptoKey:     key,
		CryptoKeyID:   cfg.CryptoKeyID,
		AllowInsecure: env != "production",
	})
	if err != nil {
		return nil, err
	}
	svc, err := connectedapp.NewService(connectedapp.Options{
		Store: queries, Tx: tx, Crypto: crypto, Limiter: a.limiter,
	})
	if err != nil {
		return nil, fmt.Errorf("build connected-app resource: %w", err)
	}
	oauthHandler, err := connectedapp.NewOAuthHandler(provider, svc, publicURL, a.logger)
	if err != nil {
		return nil, fmt.Errorf("build connected-app endpoints: %w", err)
	}
	opts.ConnectedApps = svc
	device := server.LimitEndpoint(a.limiter, "deviceAuthorization", 10, 5)
	token := server.LimitEndpoint(a.limiter, "oauthToken", 60, 20)
	revoke := server.LimitEndpoint(a.limiter, "oauthRevoke", 60, 20)
	client := server.LimitEndpointByClient(a.limiter, connectedapp.ClientRequestsPerMinute, connectedapp.ClientBurst)
	opts.Mounts = append(opts.Mounts,
		server.Mount{Pattern: "POST /oauth/device_authorization", Handler: device(api.LimitBody(client(oauthHandler.DeviceAuthorization())))},
		server.Mount{Pattern: "POST /oauth/token", Handler: token(api.LimitBody(client(oauthHandler.Token())))},
		server.Mount{Pattern: "POST /oauth/revoke", Handler: revoke(api.LimitBody(client(oauthHandler.Revocation())))},
		server.Mount{Pattern: "GET /.well-known/openid-configuration", Handler: oauthHandler.Discovery()},
	)
	return crypto, nil
}
