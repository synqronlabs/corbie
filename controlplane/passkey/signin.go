// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package passkey

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"time"

	"uuid"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// SignIn is a started passkey sign-in.
type SignIn struct {
	CeremonyID string
	Options    *protocol.CredentialAssertion
}

// BeginSignIn starts a discoverable passkey sign-in. returnTo and challenge are the dashboard's, the
// same ones provider sign-in binds the one-time code to.
func (s *Service) BeginSignIn(ctx context.Context, returnTo, challenge string) (SignIn, error) {
	normalized, err := s.codes.ValidateReturnTo(returnTo)
	if err != nil {
		return SignIn{}, err
	}
	assertion, session, err := s.wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		return SignIn{}, fmt.Errorf("passkey: begin sign-in: %w", err)
	}
	ceremonyID, err := newCeremonyID()
	if err != nil {
		return SignIn{}, err
	}
	state := signInState{Session: *session, ReturnTo: normalized, Challenge: challenge}
	if err := s.put(ctx, signInKey+ceremonyID, state); err != nil {
		return SignIn{}, err
	}
	return SignIn{CeremonyID: ceremonyID, Options: assertion}, nil
}

// FinishSignIn verifies the assertion, writes the credential record back, and returns the dashboard
// URL carrying a one-time code.
func (s *Service) FinishSignIn(ctx context.Context, ceremonyID string, body []byte) (string, error) {
	var state signInState
	if err := s.take(ctx, signInKey+ceremonyID, &state); err != nil {
		return "", err
	}
	if !state.Session.Expires.IsZero() && state.Session.Expires.Before(time.Now()) {
		return "", ErrCeremony
	}
	parsed, err := protocol.ParseCredentialRequestResponseBytes(body)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrAuthentication, err)
	}
	authenticated, credential, err := s.wa.ValidatePasskeyLogin(s.userHandler(ctx), state.Session, parsed)
	if err != nil {
		if errors.Is(err, errInternal) {
			return "", fmt.Errorf("passkey: validate assertion: %w", err)
		}
		return "", fmt.Errorf("%w: %w", ErrAuthentication, err)
	}
	u, ok := authenticated.(*user)
	if !ok {
		return "", errors.New("passkey: the library returned an unexpected user")
	}
	if err := s.writeBack(ctx, u.identityID, credential); err != nil {
		return "", err
	}
	code, err := s.codes.MintCode(ctx, u.userID, u.identityID, state.Challenge)
	if err != nil {
		return "", err
	}
	return withCode(state.ReturnTo, code), nil
}

// userHandler finds the user the credential names and checks the browser's user handle against it.
func (s *Service) userHandler(ctx context.Context) webauthn.DiscoverableUserHandler {
	return func(rawID, userHandle []byte) (webauthn.User, error) {
		subject := base64.RawURLEncoding.EncodeToString(rawID)
		row, err := s.queries.GetUserIdentityBySubject(ctx, db.GetUserIdentityBySubjectParams{Issuer: s.rpID, Subject: subject})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrAuthentication
		}
		if err != nil {
			return nil, fmt.Errorf("%w: read identity: %w", errInternal, err)
		}
		if row.UserIdentity.ProviderKind != "webauthn" || row.UserStatus != "active" ||
			!bytes.Equal(userHandle, row.UserIdentity.UserID[:]) {
			return nil, ErrAuthentication
		}
		u, err := s.webAuthnUser(ctx, row.UserIdentity.UserID, row.UserIdentity.ID)
		if errors.Is(err, identity.ErrUnauthenticated) {
			return nil, ErrAuthentication
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errInternal, err)
		}
		return u, nil
	}
}

// writeBack stores the credential record the assertion updated, as the library requires, and moves
// the identity's last-seen time forward.
func (s *Service) writeBack(ctx context.Context, identityID uuid.UUID, credential *webauthn.Credential) error {
	encoded, err := credentialJSON(credential)
	if err != nil {
		return err
	}
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.UpdateWebAuthnCredentialUsage(ctx, db.UpdateWebAuthnCredentialUsageParams{
			IdentityID: identityID, Credential: encoded, SignCount: int64(credential.Authenticator.SignCount),
		}); err != nil {
			return fmt.Errorf("passkey: write credential: %w", err)
		}
		if _, err := q.TouchUserIdentity(ctx, db.TouchUserIdentityParams{ID: identityID, Email: nil, EmailVerified: false}); err != nil {
			return fmt.Errorf("passkey: touch identity: %w", err)
		}
		return nil
	})
}

func withCode(raw, code string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set("code", code)
	u.RawQuery = q.Encode()
	return u.String()
}
