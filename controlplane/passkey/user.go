// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package passkey

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"uuid"

	"github.com/go-webauthn/webauthn/webauthn"
	"github.com/jackc/pgx/v5"

	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// user is a person as the WebAuthn library sees them.
type user struct {
	userID      uuid.UUID
	identityID  uuid.UUID
	name        string
	displayName string
	credentials []webauthn.Credential
}

func (u *user) WebAuthnID() []byte                         { return u.userID[:] }
func (u *user) WebAuthnName() string                       { return u.name }
func (u *user) WebAuthnDisplayName() string                { return u.displayName }
func (u *user) WebAuthnCredentials() []webauthn.Credential { return u.credentials }

// webAuthnUser loads an active user and every passkey they hold. identityID is set only by the
// sign-in handler, which learns it from the credential the assertion names.
func (s *Service) webAuthnUser(ctx context.Context, userID uuid.UUID, identityID uuid.UUID) (*user, error) {
	row, err := s.queries.GetUser(ctx, userID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, identity.ErrUnauthenticated
	}
	if err != nil {
		return nil, fmt.Errorf("passkey: read user: %w", err)
	}
	if row.Status != "active" {
		return nil, identity.ErrUnauthenticated
	}
	rows, err := s.queries.ListWebAuthnCredentialsByUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("passkey: read credentials: %w", err)
	}
	credentials, err := decodeCredentials(rows)
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(row.DisplayName)
	if name == "" {
		name = row.ID.String()
	}
	return &user{userID: userID, identityID: identityID, name: name, displayName: name, credentials: credentials}, nil
}

// decodeCredentials restores the library's credential records from their stored JSON.
func decodeCredentials(rows []db.WebauthnCredential) ([]webauthn.Credential, error) {
	out := make([]webauthn.Credential, len(rows))
	for i, row := range rows {
		if err := json.Unmarshal(row.Credential, &out[i]); err != nil {
			return nil, fmt.Errorf("passkey: decode credential: %w", err)
		}
	}
	return out, nil
}

// credentialJSON is the credential record as it is stored.
func credentialJSON(credential *webauthn.Credential) ([]byte, error) {
	data, err := json.Marshal(credential)
	if err != nil {
		return nil, fmt.Errorf("passkey: encode credential: %w", err)
	}
	return data, nil
}

// credentialSubject is the identity subject: the base64url credential ID.
func credentialSubject(credential *webauthn.Credential) string {
	return base64.RawURLEncoding.EncodeToString(credential.ID)
}

// credentialAAGUID is the authenticator model ID, absent unless the authenticator reported 16 bytes.
func credentialAAGUID(credential *webauthn.Credential) *uuid.UUID {
	if len(credential.Authenticator.AAGUID) != 16 {
		return nil
	}
	var id uuid.UUID
	copy(id[:], credential.Authenticator.AAGUID)
	return &id
}
