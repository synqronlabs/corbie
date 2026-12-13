// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package passkey

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/go-webauthn/webauthn/webauthn"

	"corbie.sh/controlplane/api"
	"corbie.sh/identity"
	"corbie.sh/identity/signin"
	db "corbie.sh/store/postgres/gen"
)

// ceremonyTTL bounds the time between a begin and its finish.
const ceremonyTTL = 5 * time.Minute

// The keys under which the store keeps a ceremony.
const (
	registerKey = "passkey:register:"
	signInKey   = "passkey:signin:"
)

// Store keeps short-lived ceremony state, each entry readable once. *signin.ValkeyStore implements
// it.
type Store interface {
	Put(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Take(ctx context.Context, key string) ([]byte, error)
}

// Queries are the passkey reads. *db.Queries implements it.
type Queries interface {
	GetUser(ctx context.Context, id uuid.UUID) (db.User, error)
	GetUserIdentityBySubject(ctx context.Context, arg db.GetUserIdentityBySubjectParams) (db.GetUserIdentityBySubjectRow, error)
	ListWebAuthnCredentialsByUser(ctx context.Context, userID uuid.UUID) ([]db.WebauthnCredential, error)
}

// CodeMinter is the provider sign-in flow's one-time code path. *signin.Flow implements it, so a
// passkey signs in through the same exchange and PKCE binding.
type CodeMinter interface {
	ValidateReturnTo(raw string) (string, error)
	MintCode(ctx context.Context, userID, identityID uuid.UUID, challenge string) (string, error)
}

// Options are what a Service is built from. Every field is required.
type Options struct {
	WebAuthn *webauthn.WebAuthn
	Store    Store
	Queries  Queries
	Tx       api.TxRunner
	Codes    CodeMinter
	RPID     string
}

// Service runs the passkey ceremonies and stores their results.
type Service struct {
	wa      *webauthn.WebAuthn
	store   Store
	queries Queries
	tx      api.TxRunner
	codes   CodeMinter
	rpID    string
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.WebAuthn == nil || opts.Store == nil || opts.Queries == nil || opts.Tx == nil || opts.Codes == nil {
		return nil, errors.New("passkey: the relying party, store, queries, transactions, and code minter are required")
	}
	if strings.TrimSpace(opts.RPID) == "" {
		return nil, errors.New("passkey: the relying party ID is required")
	}
	if opts.WebAuthn.Config == nil || opts.WebAuthn.Config.RPID != opts.RPID {
		return nil, errors.New("passkey: the relying party ID must match the WebAuthn configuration")
	}
	return &Service{
		wa: opts.WebAuthn, store: opts.Store, queries: opts.Queries, tx: opts.Tx, codes: opts.Codes, rpID: opts.RPID,
	}, nil
}

// registrationState is a registration's user and WebAuthn session, kept between begin and finish.
type registrationState struct {
	UserID  uuid.UUID            `json:"user_id"`
	Session webauthn.SessionData `json:"session"`
}

// signInState is a sign-in's WebAuthn session and the dashboard's return URL and challenge.
type signInState struct {
	Session   webauthn.SessionData `json:"session"`
	ReturnTo  string               `json:"return_to"`
	Challenge string               `json:"challenge"`
}

// newCeremonyID is 256 random bits, URL-safe.
func newCeremonyID() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("passkey: ceremony ID: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func (s *Service) put(ctx context.Context, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("passkey: encode ceremony: %w", err)
	}
	if err := s.store.Put(ctx, key, data, ceremonyTTL); err != nil {
		return fmt.Errorf("passkey: store ceremony: %w", err)
	}
	return nil
}

func (s *Service) take(ctx context.Context, key string, into any) error {
	data, err := s.store.Take(ctx, key)
	if errors.Is(err, signin.ErrMissing) {
		return ErrCeremony
	}
	if err != nil {
		return fmt.Errorf("passkey: read ceremony: %w", err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		return fmt.Errorf("passkey: decode ceremony: %w", err)
	}
	return nil
}

// audit records a linked passkey. It names the provider kind and the identity, never a credential
// or an address.
func (s *Service) audit(ctx context.Context, q db.Querier, userID, identityID uuid.UUID) error {
	return identity.RecordAudit(ctx, q, identity.AuditEvent{
		ActorID: userID.String(), ActorKind: identity.AuditHuman,
		Action: "identity.link", ResourceType: "user_identity", ResourceID: identityID.String(), Status: "success",
		Details: map[string]any{"provider_kind": "webauthn"},
	})
}
