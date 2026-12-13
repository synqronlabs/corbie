// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package passkey

import (
	"context"
	"fmt"
	"time"

	"uuid"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"corbie.sh/controlplane/api"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// Registration is a started passkey registration.
type Registration struct {
	CeremonyID string
	Options    *protocol.CredentialCreation
}

// BeginRegistration starts attaching a passkey to the signed-in user. The user must be signed in
// with a session; the browser answers the options and posts the response to FinishRegistration.
func (s *Service) BeginRegistration(ctx context.Context, userID uuid.UUID) (Registration, error) {
	u, err := s.webAuthnUser(ctx, userID, uuid.Nil())
	if err != nil {
		return Registration{}, err
	}
	creation, session, err := s.wa.BeginRegistration(u,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementRequired,
			UserVerification: protocol.VerificationRequired,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithExclusions(webauthn.Credentials(u.credentials).CredentialDescriptors()),
	)
	if err != nil {
		return Registration{}, fmt.Errorf("passkey: begin registration: %w", err)
	}
	ceremonyID, err := newCeremonyID()
	if err != nil {
		return Registration{}, err
	}
	state := registrationState{UserID: userID, Session: *session}
	if err := s.put(ctx, registerKey+ceremonyID, state); err != nil {
		return Registration{}, err
	}
	return Registration{CeremonyID: ceremonyID, Options: creation}, nil
}

// FinishRegistration verifies the browser's answer and attaches the credential to the signed-in
// user. A credential already attached to any account is identity.ErrSignInMethodLinked.
func (s *Service) FinishRegistration(ctx context.Context, userID uuid.UUID, ceremonyID string, body []byte) (db.UserIdentity, error) {
	var state registrationState
	if err := s.take(ctx, registerKey+ceremonyID, &state); err != nil {
		return db.UserIdentity{}, err
	}
	if state.UserID != userID {
		return db.UserIdentity{}, ErrCeremony
	}
	if !state.Session.Expires.IsZero() && state.Session.Expires.Before(time.Now()) {
		return db.UserIdentity{}, ErrCeremony
	}
	u, err := s.webAuthnUser(ctx, userID, uuid.Nil())
	if err != nil {
		return db.UserIdentity{}, err
	}
	parsed, err := protocol.ParseCredentialCreationResponseBytes(body)
	if err != nil {
		return db.UserIdentity{}, fmt.Errorf("%w: %w", ErrInvalidRegistration, err)
	}
	credential, err := s.wa.CreateCredential(u, state.Session, parsed)
	if err != nil {
		return db.UserIdentity{}, fmt.Errorf("%w: %w", ErrInvalidRegistration, err)
	}
	return s.storeCredential(ctx, userID, credential)
}

// storeCredential writes the identity and its credential record in one transaction, with the audit
// row. The unique (issuer, subject) turns a duplicate registration into a conflict.
func (s *Service) storeCredential(ctx context.Context, userID uuid.UUID, credential *webauthn.Credential) (db.UserIdentity, error) {
	encoded, err := credentialJSON(credential)
	if err != nil {
		return db.UserIdentity{}, err
	}
	var created db.UserIdentity
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		row, err := q.CreateUserIdentity(ctx, db.CreateUserIdentityParams{
			UserID: userID, Issuer: s.rpID, Subject: credentialSubject(credential),
			ProviderKind: "webauthn", Email: nil, EmailVerified: false,
		})
		if api.IsUniqueViolation(err) {
			return identity.ErrSignInMethodLinked
		}
		if err != nil {
			return fmt.Errorf("passkey: create identity: %w", err)
		}
		if _, err := q.CreateWebAuthnCredential(ctx, db.CreateWebAuthnCredentialParams{
			IdentityID: row.ID, RpID: s.rpID, Credential: encoded,
			Aaguid: credentialAAGUID(credential), SignCount: int64(credential.Authenticator.SignCount),
		}); err != nil {
			return fmt.Errorf("passkey: create credential: %w", err)
		}
		if err := s.audit(ctx, q, userID, row.ID); err != nil {
			return err
		}
		created = row
		return nil
	})
	return created, err
}
