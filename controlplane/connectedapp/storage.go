// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package connectedapp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/jackc/pgx/v5"
	"github.com/zitadel/oidc/v3/pkg/oidc"
	"github.com/zitadel/oidc/v3/pkg/op"

	"corbie.sh/controlplane/api"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// deviceStore is all the OIDC library needs for the device authorization
// endpoint. Everything else in op.Storage exists to satisfy the interface and
// refuses, because Corbie runs no authorization-code, JWT-profile, or
// introspection flow.
type deviceStore interface {
	GetAppClientByClientID(ctx context.Context, clientID string) (db.AppClient, error)
	CreateDeviceAuthorization(ctx context.Context, arg db.CreateDeviceAuthorizationParams) (db.AppDeviceAuthorization, error)
	GetDeviceAuthorizationByDeviceCode(ctx context.Context, deviceCodeHash []byte) (db.GetDeviceAuthorizationByDeviceCodeRow, error)
	DeleteExpiredDeviceAuthorizations(ctx context.Context) (int64, error)
}

// Storage implements the OIDC library's storage interfaces for the device
// authorization endpoint. It refuses every flow Corbie does not run.
type Storage struct {
	store deviceStore
	now   func() time.Time
}

// NewStorage returns the storage; now defaults to time.Now.
func NewStorage(store deviceStore, now func() time.Time) (*Storage, error) {
	if store == nil {
		return nil, errors.New("connectedapp: a storage is required")
	}
	if now == nil {
		now = time.Now
	}
	return &Storage{store: store, now: now}, nil
}

// GetClientByClientID loads a registered, active app as the library's client.
func (s *Storage) GetClientByClientID(ctx context.Context, clientID string) (op.Client, error) {
	app, err := s.store.GetAppClientByClientID(ctx, clientID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidClient
	}
	if err != nil {
		return nil, fmt.Errorf("connectedapp: read client: %w", err)
	}
	if app.Status != "active" {
		return nil, ErrInvalidClient
	}
	return client{app: app}, nil
}

// StoreDeviceAuthorization stores one pending flow, with both codes hashed and
// the requested scopes checked against the app's registration.
func (s *Storage) StoreDeviceAuthorization(ctx context.Context, clientID, deviceCode, userCode string, expires time.Time, scopes []string) error {
	app, err := s.store.GetAppClientByClientID(ctx, clientID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrInvalidClient
	}
	if err != nil {
		return fmt.Errorf("connectedapp: read client: %w", err)
	}
	if app.Status != "active" {
		return ErrInvalidClient
	}
	if err := checkRequestedScopes(app.Scopes, scopes); err != nil {
		return err
	}
	// A user code is low entropy, so expired flows are purged whenever a new
	// one starts rather than kept around.
	if _, err := s.store.DeleteExpiredDeviceAuthorizations(ctx); err != nil {
		return fmt.Errorf("connectedapp: purge expired flows: %w", err)
	}
	_, err = s.store.CreateDeviceAuthorization(ctx, db.CreateDeviceAuthorizationParams{
		AppClientID:     app.ID,
		DeviceCodeHash:  identity.HashToken(deviceCode),
		UserCodeHash:    identity.HashToken(canonicalUserCode(userCode)),
		RequestedScopes: scopes,
		ExpiresAt:       expires,
	})
	if api.IsUniqueViolation(err) {
		return op.ErrDuplicateUserCode
	}
	if err != nil {
		return fmt.Errorf("connectedapp: store device authorization: %w", err)
	}
	return nil
}

// GetDeviceAuthorizatonState is the poll the library's device token handler
// would read. Corbie's token endpoint reads the same rows directly, so this
// stays for the interface and returns the state faithfully.
func (s *Storage) GetDeviceAuthorizatonState(ctx context.Context, clientID, deviceCode string) (*op.DeviceAuthorizationState, error) {
	row, err := s.store.GetDeviceAuthorizationByDeviceCode(ctx, identity.HashToken(deviceCode))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrInvalidGrant
	}
	if err != nil {
		return nil, fmt.Errorf("connectedapp: read device authorization: %w", err)
	}
	authorization := row.AppDeviceAuthorization
	if row.ClientID != clientID {
		return nil, ErrInvalidGrant
	}
	state := &op.DeviceAuthorizationState{
		ClientID: clientID,
		Scopes:   authorization.RequestedScopes,
		Expires:  authorization.ExpiresAt,
	}
	switch authorization.Status {
	case "approved", "consumed":
		state.Done = true
		state.Subject = authorization.InstallationID.String()
		state.Scopes = authorization.GrantedScopes
		if authorization.ApprovedAt.Valid {
			state.AuthTime = authorization.ApprovedAt.Time
		}
	case "denied":
		state.Denied = true
	}
	return state, nil
}

// checkRequestedScopes refuses a device flow asking for more than the app was
// registered for. offline_access is the one scope outside the API catalog,
// because it only asks for a refresh token.
func checkRequestedScopes(registered, requested []string) error {
	if len(requested) == 0 {
		return nil
	}
	for _, scope := range requested {
		if identity.IsOfflineAccess(scope) {
			continue
		}
		if !slices.Contains(registered, scope) || !identity.AppScopeAllowed(scope) {
			return oidc.ErrInvalidScope().WithDescription("scope %s is not registered for this app", scope)
		}
	}
	return nil
}

// client is a registered app as the OIDC library sees it: a public native
// client with the device-code and refresh-token grants and no redirects, since
// the device flow never redirects.
type client struct {
	app db.AppClient
}

func (c client) GetID() string                       { return c.app.ClientID }
func (c client) RedirectURIs() []string              { return nil }
func (c client) PostLogoutRedirectURIs() []string    { return nil }
func (c client) ApplicationType() op.ApplicationType { return op.ApplicationTypeNative }
func (c client) AuthMethod() oidc.AuthMethod         { return oidc.AuthMethodNone }
func (c client) ResponseTypes() []oidc.ResponseType  { return nil }
func (c client) GrantTypes() []oidc.GrantType {
	return []oidc.GrantType{oidc.GrantTypeDeviceCode, oidc.GrantTypeRefreshToken}
}
func (c client) LoginURL(string) string              { return "" }
func (c client) AccessTokenType() op.AccessTokenType { return op.AccessTokenTypeBearer }
func (c client) IDTokenLifetime() time.Duration      { return 0 }
func (c client) DevMode() bool                       { return false }
func (c client) RestrictAdditionalIdTokenScopes() func([]string) []string {
	return func(scopes []string) []string { return scopes }
}
func (c client) RestrictAdditionalAccessTokenScopes() func([]string) []string {
	return func(scopes []string) []string { return scopes }
}
func (c client) IsScopeAllowed(scope string) bool {
	return identity.AppScopeAllowed(scope) || identity.IsOfflineAccess(scope)
}
func (c client) IDTokenUserinfoClaimsAssertion() bool { return false }
func (c client) ClockSkew() time.Duration             { return 0 }

// The flows Corbie does not run. Each refusal is explicit, so a request that
// somehow reaches one fails closed instead of minting something.

// Health reports the storage healthy; the device endpoint does not probe it.
func (s *Storage) Health(context.Context) error { return nil }

// AuthorizeClientIDSecret refuses client authentication: connected apps are public clients.
func (s *Storage) AuthorizeClientIDSecret(context.Context, string, string) error {
	return ErrInvalidClient
}

// CreateAuthRequest refuses the authorization-code flow, which Corbie does not offer.
func (s *Storage) CreateAuthRequest(context.Context, *oidc.AuthRequest, string) (op.AuthRequest, error) {
	return nil, errors.New("connectedapp: the authorization-code flow is not offered")
}

// AuthRequestByID refuses the authorization-code flow, which Corbie does not offer.
func (s *Storage) AuthRequestByID(context.Context, string) (op.AuthRequest, error) {
	return nil, errors.New("connectedapp: the authorization-code flow is not offered")
}

// AuthRequestByCode refuses the authorization-code flow, which Corbie does not offer.
func (s *Storage) AuthRequestByCode(context.Context, string) (op.AuthRequest, error) {
	return nil, errors.New("connectedapp: the authorization-code flow is not offered")
}

// SaveAuthCode refuses the authorization-code flow, which Corbie does not offer.
func (s *Storage) SaveAuthCode(context.Context, string, string) error {
	return errors.New("connectedapp: the authorization-code flow is not offered")
}

// DeleteAuthRequest is unused: no authorization-code flow exists to clean up.
func (s *Storage) DeleteAuthRequest(context.Context, string) error { return nil }

// CreateAccessToken refuses: token issuance goes through the connected-app service.
func (s *Storage) CreateAccessToken(context.Context, op.TokenRequest) (string, time.Time, error) {
	return "", time.Time{}, errors.New("connectedapp: token issuance goes through the connected-app service")
}

// CreateAccessAndRefreshTokens refuses: token issuance goes through the connected-app service.
func (s *Storage) CreateAccessAndRefreshTokens(context.Context, op.TokenRequest, string) (string, string, time.Time, error) {
	return "", "", time.Time{}, errors.New("connectedapp: token issuance goes through the connected-app service")
}

// TokenRequestByRefreshToken refuses: refresh rotation goes through the connected-app service.
func (s *Storage) TokenRequestByRefreshToken(context.Context, string) (op.RefreshTokenRequest, error) {
	return nil, op.ErrInvalidRefreshToken
}

// TerminateSession is unused: apps have no browser session to end.
func (s *Storage) TerminateSession(context.Context, string, string) error { return nil }

// RevokeToken refuses: revocation goes through the connected-app service.
func (s *Storage) RevokeToken(context.Context, string, string, string) *oidc.Error {
	return oidc.ErrUnsupportedGrantType()
}

// GetRefreshTokenInfo refuses: refresh tokens are opaque hashes, not JWTs.
func (s *Storage) GetRefreshTokenInfo(context.Context, string, string) (string, string, error) {
	return "", "", op.ErrInvalidRefreshToken
}

// SigningKey refuses: Corbie issues no ID tokens.
func (s *Storage) SigningKey(context.Context) (op.SigningKey, error) {
	return nil, errors.New("connectedapp: no ID tokens are issued")
}

// SignatureAlgorithms refuses: Corbie issues no ID tokens.
func (s *Storage) SignatureAlgorithms(context.Context) ([]jose.SignatureAlgorithm, error) {
	return nil, errors.New("connectedapp: no ID tokens are issued")
}

// KeySet refuses: Corbie publishes no signing keys.
func (s *Storage) KeySet(context.Context) ([]op.Key, error) {
	return nil, errors.New("connectedapp: no ID tokens are issued")
}

// SetUserinfoFromScopes is unused and writes nothing.
func (s *Storage) SetUserinfoFromScopes(context.Context, *oidc.UserInfo, string, string, []string) error {
	return nil
}

// SetUserinfoFromToken refuses: Corbie issues no ID tokens.
func (s *Storage) SetUserinfoFromToken(context.Context, *oidc.UserInfo, string, string, string) error {
	return errors.New("connectedapp: no ID tokens are issued")
}

// SetIntrospectionFromToken refuses: introspection is not offered.
func (s *Storage) SetIntrospectionFromToken(context.Context, *oidc.IntrospectionResponse, string, string, string) error {
	return errors.New("connectedapp: introspection is not offered")
}

// GetPrivateClaimsFromScopes adds no claims.
func (s *Storage) GetPrivateClaimsFromScopes(context.Context, string, string, []string) (map[string]any, error) {
	return nil, nil
}

// GetKeyByIDAndClientID refuses: apps register no client keys.
func (s *Storage) GetKeyByIDAndClientID(context.Context, string, string) (*jose.JSONWebKey, error) {
	return nil, errors.New("connectedapp: no client keys are registered")
}

// ValidateJWTProfileScopes passes the scopes through; JWT profile is refused elsewhere.
func (s *Storage) ValidateJWTProfileScopes(_ context.Context, _ string, scopes []string) ([]string, error) {
	return scopes, nil
}

// The provider requires these interfaces at build time.
var (
	_ op.Storage                    = (*Storage)(nil)
	_ op.DeviceAuthorizationStorage = (*Storage)(nil)
)
