// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package connectedapp

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/zitadel/oidc/v3/pkg/oidc"
	"github.com/zitadel/oidc/v3/pkg/op"

	"corbie.sh/identity"
	"corbie.sh/telemetry"
)

// ProviderConfig is what the OIDC provider is built from.
type ProviderConfig struct {
	// Issuer is the control plane's public URL, which is the token issuer.
	Issuer string
	// DashboardURL is where a user enters a device code. The flow's
	// verification URI points at it, not at the API, because the API is a
	// different host.
	DashboardURL string
	// CryptoKey encrypts app access tokens; it is 32 bytes from OpenBao.
	CryptoKey [32]byte
	// CryptoKeyID names the key, so a rotation can be told apart.
	CryptoKeyID string
	// AllowInsecure permits an http issuer in development.
	AllowInsecure bool
}

// NewProvider builds the OIDC provider. Only its device authorization endpoint
// is used: the token endpoint is Corbie's own (see the package comment).
func NewProvider(storage *Storage, config ProviderConfig) (*op.Provider, error) {
	if strings.TrimSpace(config.Issuer) == "" {
		return nil, errors.New("connectedapp: an issuer is required")
	}
	if strings.TrimSpace(config.DashboardURL) == "" {
		return nil, errors.New("connectedapp: a dashboard URL is required")
	}
	oauthConfig := &op.Config{
		CryptoKey:             config.CryptoKey,
		CryptoKeyId:           config.CryptoKeyID,
		GrantTypeRefreshToken: true,
		DeviceAuthorization: op.DeviceAuthorizationConfig{
			Lifetime:     10 * time.Minute,
			PollInterval: 5 * time.Second,
			// The consent page is the dashboard's, so it is named directly; the
			// path form would resolve against the API's issuer.
			UserFormURL: strings.TrimRight(config.DashboardURL, "/") + "/connected-apps",
			UserCode:    op.UserCodeBase20,
		},
	}
	options := []op.Option{op.WithCrypto(op.NewAES256GCMCrypto(config.CryptoKey, config.CryptoKeyID))}
	if config.AllowInsecure {
		options = append(options, op.WithAllowInsecure())
	}
	provider, err := op.NewProvider(oauthConfig, storage, op.StaticIssuer(config.Issuer), options...)
	if err != nil {
		return nil, fmt.Errorf("connectedapp: build OIDC provider: %w", err)
	}
	return provider, nil
}

// OAuthHandler serves the app-facing OAuth endpoints: device authorization,
// token, revocation, and discovery. They are public and authenticate the app
// by its client ID, not a session.
type OAuthHandler struct {
	provider *op.Provider
	svc      *Service
	issuer   string
	logger   *slog.Logger
}

// NewOAuthHandler returns the handler; logger defaults to slog.Default.
func NewOAuthHandler(provider *op.Provider, svc *Service, issuer string, logger *slog.Logger) (*OAuthHandler, error) {
	if provider == nil || svc == nil {
		return nil, errors.New("connectedapp: a provider and service are required")
	}
	if logger == nil {
		logger = slog.Default()
	}
	return &OAuthHandler{provider: provider, svc: svc, issuer: issuer, logger: logger}, nil
}

// DeviceAuthorization starts a flow: it validates the client and the requested
// scopes for a correct OAuth error, then runs the library's endpoint.
func (h *OAuthHandler) DeviceAuthorization() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			h.badForm(w, r, err)
			return
		}
		clientID := r.Form.Get("client_id")
		client, err := h.svc.Client(r.Context(), clientID)
		if err != nil {
			h.clientFailure(w, r, clientID, err)
			return
		}
		for _, scope := range strings.Fields(r.Form.Get("scope")) {
			if identity.IsOfflineAccess(scope) {
				continue
			}
			if !identity.AppScopeAllowed(scope) || !slices.Contains(client.Scopes, scope) {
				writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "the app is not registered for "+scope)
				return
			}
		}
		r = r.WithContext(op.ContextWithIssuer(r.Context(), h.issuer))
		if err := op.DeviceAuthorization(w, r, h.provider); err != nil {
			h.log(r).WarnContext(r.Context(), "device authorization failed", "client_id", clientID, "err", err)
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "the device authorization request was refused")
		}
	})
}

// clientFailure answers a client lookup that failed. An unknown or suspended app is the client's
// mistake, invalid_client (RFC 6749 section 5.2); any other failure is the server's, logged and
// answered server_error so that an outage is not reported to the app as a bad registration.
func (h *OAuthHandler) clientFailure(w http.ResponseWriter, r *http.Request, clientID string, err error) {
	if errors.Is(err, ErrInvalidClient) {
		h.log(r).DebugContext(r.Context(), "connected-app client refused", "client_id", clientID)
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "the client is unknown or suspended")
		return
	}
	h.log(r).ErrorContext(r.Context(), "connected-app client lookup failed", "client_id", clientID, "err", err)
	writeOAuthError(w, http.StatusInternalServerError, "server_error", "the request could not be completed")
}

// badForm answers a request body that is not a form. The cause is the client's, so it is logged
// at debug; the form's values are never logged, because they carry codes and tokens.
func (h *OAuthHandler) badForm(w http.ResponseWriter, r *http.Request, err error) {
	h.log(r).DebugContext(r.Context(), "connected-app OAuth form could not be parsed", "path", r.URL.Path, "err", err)
	writeOAuthError(w, http.StatusBadRequest, "invalid_request", "the form could not be parsed")
}

// log is the handler's logger with the request's trace.
func (h *OAuthHandler) log(r *http.Request) *slog.Logger {
	return telemetry.LoggerWithTrace(h.logger, r.Context())
}

// Token answers the device-code and refresh-token grants. It is Corbie's own
// endpoint rather than the library's, because the library's refresh path mints
// an ID token unconditionally and apps receive access and refresh tokens only.
func (h *OAuthHandler) Token() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			h.badForm(w, r, err)
			return
		}
		ctx := r.Context()
		var (
			tokens Tokens
			err    error
		)
		switch r.Form.Get("grant_type") {
		case string(oidc.GrantTypeDeviceCode):
			tokens, err = h.svc.ExchangeDeviceCode(ctx, r.Form.Get("client_id"), r.Form.Get("device_code"))
		case string(oidc.GrantTypeRefreshToken):
			tokens, err = h.svc.Refresh(ctx, r.Form.Get("client_id"), r.Form.Get("refresh_token"))
		default:
			err = ErrUnsupportedGrant
		}
		if err != nil {
			writeOAuthFailure(w, r, h.log(r), err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":  tokens.AccessToken,
			"token_type":    string(oidc.BearerToken),
			"expires_in":    tokens.ExpiresIn,
			"refresh_token": tokens.RefreshToken,
			"scope":         strings.Join(tokens.Scopes, " "),
		})
	})
}

// Revocation ends a token pair. RFC 7009 requires a 200 whether or not the
// token was known.
func (h *OAuthHandler) Revocation() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			h.badForm(w, r, err)
			return
		}
		if err := h.svc.RevokeToken(r.Context(), r.Form.Get("client_id"), r.Form.Get("token")); err != nil {
			h.log(r).ErrorContext(r.Context(), "revoke connected-app token", "err", err)
		}
		w.WriteHeader(http.StatusOK)
	})
}

// Discovery is the small document a client needs to find the two endpoints; it
// advertises no flows Corbie does not run.
func (h *OAuthHandler) Discovery() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                                h.issuer,
			"device_authorization_endpoint":         h.issuer + "/oauth/device_authorization",
			"token_endpoint":                        h.issuer + "/oauth/token",
			"revocation_endpoint":                   h.issuer + "/oauth/revoke",
			"grant_types_supported":                 []string{string(oidc.GrantTypeDeviceCode), string(oidc.GrantTypeRefreshToken)},
			"token_endpoint_auth_methods_supported": []string{"none"},
			"response_types_supported":              []string{},
		})
	})
}

// writeOAuthFailure maps a token exchange failure to its RFC code.
func writeOAuthFailure(w http.ResponseWriter, r *http.Request, logger *slog.Logger, err error) {
	switch {
	case errors.Is(err, ErrAuthorizationPending):
		writeOAuthError(w, http.StatusBadRequest, "authorization_pending", "the user has not approved yet")
	case errors.Is(err, ErrSlowDown):
		writeOAuthError(w, http.StatusBadRequest, "slow_down", "poll slower")
	case errors.Is(err, ErrAccessDenied):
		writeOAuthError(w, http.StatusBadRequest, "access_denied", "the user denied the request")
	case errors.Is(err, ErrExpiredToken):
		writeOAuthError(w, http.StatusBadRequest, "expired_token", "the device code expired")
	case errors.Is(err, ErrInvalidGrant):
		writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "the grant is invalid")
	case errors.Is(err, ErrInvalidScope):
		writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "the requested scope is invalid")
	case errors.Is(err, ErrInvalidClient):
		writeOAuthError(w, http.StatusUnauthorized, "invalid_client", "the client is unknown or suspended")
	case errors.Is(err, ErrUnsupportedGrant):
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "the grant type is not supported")
	default:
		logger.ErrorContext(r.Context(), "connected-app token exchange failed", "err", err)
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "the token could not be issued")
	}
}

// writeOAuthError writes the OAuth error object.
func writeOAuthError(w http.ResponseWriter, status int, code, description string) {
	body := map[string]string{"error": code}
	if description != "" {
		body["error_description"] = description
	}
	writeJSON(w, status, body)
}

// writeJSON writes one JSON response with the caching headers OAuth requires.
func writeJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Default().Error("write connected-app response", "err", err)
	}
}
