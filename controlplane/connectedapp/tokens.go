// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package connectedapp

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// Tokens is one issued token pair.
type Tokens struct {
	AccessToken  string
	RefreshToken string
	ExpiresIn    int
	Scopes       []string
}

// ExchangeDeviceCode turns an approved device code into the app's first token
// pair. The code issues one pair: the state is consumed in the same
// transaction, so a repeated poll cannot mint another.
func (s *Service) ExchangeDeviceCode(ctx context.Context, clientID, deviceCode string) (Tokens, error) {
	row, err := s.store.GetDeviceAuthorizationByDeviceCode(ctx, identity.HashToken(deviceCode))
	if errors.Is(err, pgx.ErrNoRows) {
		return Tokens{}, ErrInvalidGrant
	}
	if err != nil {
		return Tokens{}, fmt.Errorf("connectedapp: read device code: %w", err)
	}
	if row.ClientID != clientID || row.ClientStatus != "active" {
		return Tokens{}, ErrInvalidGrant
	}
	if err := deviceStateError(row, s.now()); err != nil {
		return Tokens{}, err
	}

	installationID := *row.AppDeviceAuthorization.InstallationID
	installation, err := s.store.GetInstallationByID(ctx, installationID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Tokens{}, ErrInvalidGrant
	}
	if err != nil {
		return Tokens{}, fmt.Errorf("connectedapp: read installation: %w", err)
	}
	if installation.AppInstallation.Status != "active" || installation.ClientStatus != "active" {
		return Tokens{}, ErrInvalidGrant
	}

	var tokens Tokens
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		n, err := q.ConsumeDeviceAuthorization(ctx, row.AppDeviceAuthorization.ID)
		if err != nil {
			return fmt.Errorf("connectedapp: consume device code: %w", err)
		}
		if n == 0 {
			return ErrInvalidGrant
		}
		tokens, _, err = s.issue(ctx, q, installationID)
		return err
	})
	if err != nil {
		return Tokens{}, err
	}
	tokens.Scopes = installation.AppInstallation.GrantedScopes
	return tokens, nil
}

// deviceStateError reports why a flow cannot issue tokens yet, if it cannot.
func deviceStateError(row db.GetDeviceAuthorizationByDeviceCodeRow, now time.Time) error {
	if now.After(row.AppDeviceAuthorization.ExpiresAt) {
		return ErrExpiredToken
	}
	switch row.AppDeviceAuthorization.Status {
	case "pending":
		return ErrAuthorizationPending
	case "denied":
		return ErrAccessDenied
	case "consumed":
		return ErrInvalidGrant
	case "approved":
		if row.AppDeviceAuthorization.InstallationID == nil {
			return ErrInvalidGrant
		}
		return nil
	default:
		return ErrInvalidGrant
	}
}

// Refresh rotates a refresh token. Presenting a token that was already rotated
// is treated as theft: the installation is revoked and every token it holds
// stops working on the next request.
func (s *Service) Refresh(ctx context.Context, clientID, refreshToken string) (Tokens, error) {
	row, err := s.store.GetAppTokenByRefreshHash(ctx, identity.HashToken(refreshToken))
	if errors.Is(err, pgx.ErrNoRows) {
		return Tokens{}, ErrInvalidGrant
	}
	if err != nil {
		return Tokens{}, fmt.Errorf("connectedapp: read refresh token: %w", err)
	}
	if row.ClientID != clientID {
		return Tokens{}, ErrInvalidGrant
	}
	if row.AppToken.RefreshRevokedAt.Valid {
		// Reuse of a rotated token: end the installation rather than hand out
		// another pair. A failure to revoke is returned as the server's own, so
		// the caller logs it; the request is refused either way, and a retry
		// with the same token tries the revocation again.
		if err := s.revokeInstallation(ctx, row.AppInstallation.TenantID, row.AppInstallation.ID); err != nil {
			return Tokens{}, fmt.Errorf("connectedapp: revoke installation after refresh token reuse: %w", err)
		}
		return Tokens{}, ErrInvalidGrant
	}
	if row.AppToken.RevokedAt.Valid || !s.now().Before(row.AppToken.RefreshExpiresAt) {
		return Tokens{}, ErrInvalidGrant
	}
	if row.AppInstallation.Status != "active" || row.ClientStatus != "active" {
		return Tokens{}, ErrInvalidGrant
	}

	var tokens Tokens
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		issued, replacement, err := s.issue(ctx, q, row.AppInstallation.ID)
		if err != nil {
			return err
		}
		n, err := q.RotateAppToken(ctx, db.RotateAppTokenParams{ID: row.AppToken.ID, ReplacedBy: pgtypeUUID(replacement)})
		if err != nil {
			return fmt.Errorf("connectedapp: rotate refresh token: %w", err)
		}
		if n == 0 {
			return ErrInvalidGrant
		}
		tokens = issued
		return nil
	})
	if err != nil {
		return Tokens{}, err
	}
	tokens.Scopes = row.AppInstallation.GrantedScopes
	return tokens, nil
}

// RevokeToken revokes a refresh token's pair. An unknown token is not an
// error (RFC 7009): the client is told nothing either way.
func (s *Service) RevokeToken(ctx context.Context, clientID, token string) error {
	row, err := s.store.GetAppTokenByRefreshHash(ctx, identity.HashToken(token))
	if errors.Is(err, pgx.ErrNoRows) {
		return s.revokeAccessToken(ctx, clientID, token)
	}
	if err != nil {
		return fmt.Errorf("connectedapp: read revoked token: %w", err)
	}
	if row.ClientID != clientID {
		return nil
	}
	_, err = s.store.RevokeAppToken(ctx, row.AppToken.ID)
	if err != nil {
		return fmt.Errorf("connectedapp: revoke token: %w", err)
	}
	return nil
}

// revokeAccessToken revokes an access token, which is the library's encrypted
// value rather than a stored hash, by its row ID.
func (s *Service) revokeAccessToken(ctx context.Context, clientID, token string) error {
	plaintext, err := s.crypto.Decrypt(token)
	if err != nil {
		return nil
	}
	tokenPart, _, ok := strings.Cut(plaintext, ":")
	if !ok {
		return nil
	}
	id, err := uuid.Parse(tokenPart)
	if err != nil {
		return nil
	}
	row, err := s.store.GetAppToken(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("connectedapp: read access token: %w", err)
	}
	if row.ClientID != clientID {
		return nil
	}
	if _, err := s.store.RevokeAppToken(ctx, row.AppToken.ID); err != nil {
		return fmt.Errorf("connectedapp: revoke access token: %w", err)
	}
	return nil
}

// issue stores a token row and returns the pair. The access token's row ID is
// its only stored form; the token itself is the library's encrypted
// "<token id>:<installation id>" value.
func (s *Service) issue(ctx context.Context, q db.Querier, installationID uuid.UUID) (Tokens, uuid.UUID, error) {
	refreshToken, refreshHash, err := identity.NewToken(identity.TokenPrefixAppRefresh)
	if err != nil {
		return Tokens{}, uuid.Nil(), fmt.Errorf("connectedapp: mint refresh token: %w", err)
	}
	now := s.now()
	row, err := q.CreateAppToken(ctx, db.CreateAppTokenParams{
		InstallationID:   installationID,
		RefreshTokenHash: refreshHash,
		ExpiresAt:        now.Add(AccessTokenLifetime),
		RefreshExpiresAt: now.Add(RefreshTokenLifetime),
	})
	if err != nil {
		return Tokens{}, uuid.Nil(), fmt.Errorf("connectedapp: store token: %w", err)
	}
	accessToken, err := s.crypto.Encrypt(row.ID.String() + ":" + installationID.String())
	if err != nil {
		return Tokens{}, uuid.Nil(), fmt.Errorf("connectedapp: encrypt access token: %w", err)
	}
	return Tokens{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresIn:    int(AccessTokenLifetime / time.Second),
	}, row.ID, nil
}

// revokeInstallation ends an installation and its tokens, addressed by the
// installation's own workspace.
func (s *Service) revokeInstallation(ctx context.Context, tenantID, installationID uuid.UUID) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.RevokeInstallation(ctx, db.RevokeInstallationParams{ID: installationID, TenantID: tenantID}); err != nil {
			return fmt.Errorf("connectedapp: revoke installation: %w", err)
		}
		return q.RevokeInstallationTokens(ctx, installationID)
	})
}

func pgtypeUUID(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil() {
		return nil
	}
	return &id
}
