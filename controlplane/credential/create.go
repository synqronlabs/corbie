// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package credential

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/credentials"
	"corbie.sh/egresspool"
	"corbie.sh/mail/mailfacts"
	db "corbie.sh/store/postgres/gen"
)

const (
	// usernameAttempts bounds how often creation draws a new username after a collision.
	usernameAttempts = 5
	// usernameRandomBytes is the random part of a generated username: 12 hex characters.
	usernameRandomBytes = 6
	// secretRandomBytes is the random part of a generated secret.
	secretRandomBytes = 24
	// usernamePrefix starts every generated username; with the stream code and a 12-hex suffix it
	// stays inside the contract's 20-character limit.
	usernamePrefix = "crb_"
)

// Issued is a new credential and the plaintext secret shown exactly once.
type Issued struct {
	Credential db.ListenerCredential
	Secret     string
}

// listenerTypeAllowed reports whether a listener type may carry a credential. A submission
// listener's credential authenticates SMTP submission; an MTA listener's authenticates the client
// notification channel.
func listenerTypeAllowed(listenerType string) bool {
	return listenerType == mailfacts.ListenerSubmission || listenerType == mailfacts.ListenerMTA
}

// Create issues a credential for one of the workspace's listeners. It holds the workspace so two
// requests cannot both pass the same quota, and retries a username collision.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) (Issued, error) {
	var issued Issued
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.LockTenantForCredentialCreate(ctx, t.ID); err != nil {
			return fmt.Errorf("credential: lock workspace: %w", err)
		}
		listener, err := q.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: listenerID, TenantID: t.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrListenerNotFound
		}
		if err != nil {
			return fmt.Errorf("credential: read listener: %w", err)
		}
		if !listenerTypeAllowed(listener.ListenerType) {
			return ErrListenerType
		}
		if err := checkQuota(ctx, q, t.ID, listener.ID); err != nil {
			return err
		}
		code, err := streamCode(listener.StreamType)
		if err != nil {
			return fmt.Errorf("credential: %w", err)
		}
		issued, err = issue(ctx, q, t.ID, listener.ID, code)
		return err
	})
	if err != nil {
		return Issued{}, err
	}
	return issued, nil
}

// issue draws a username and secret, hashes the secret, and inserts the credential. It returns a
// fresh pair when the username is taken.
func issue(ctx context.Context, q db.Querier, tenantID, listenerID uuid.UUID, code string) (Issued, error) {
	for range usernameAttempts {
		suffix, err := randomHex(usernameRandomBytes)
		if err != nil {
			return Issued{}, fmt.Errorf("credential: generate username: %w", err)
		}
		secret, err := randomSecret()
		if err != nil {
			return Issued{}, fmt.Errorf("credential: generate secret: %w", err)
		}
		hash, err := credentials.Hash(secret)
		if err != nil {
			return Issued{}, fmt.Errorf("credential: hash secret: %w", err)
		}
		row, err := q.CreateListenerCredential(ctx, db.CreateListenerCredentialParams{
			TenantID:   tenantID,
			ListenerID: listenerID,
			Username:   usernamePrefix + code + "_" + suffix,
			SecretHash: hash,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return Issued{}, fmt.Errorf("credential: insert: %w", err)
		}
		return Issued{Credential: row, Secret: secret}, nil
	}
	return Issued{}, errors.New("credential: exhausted username collision retries")
}

// streamCode is the two- or three-letter stream marker in a generated username.
func streamCode(streamType string) (string, error) {
	switch streamType {
	case egresspool.StreamTypeTransactional:
		return "tx", nil
	case egresspool.StreamTypeMarketing:
		return "mk", nil
	case egresspool.StreamTypeSystem:
		return "sys", nil
	default:
		return "", fmt.Errorf("unsupported listener stream type %q", streamType)
	}
}

// randomHex returns n random bytes as hex.
func randomHex(n int) (string, error) {
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return hex.EncodeToString(raw), nil
}

// randomSecret returns a base64url secret with 192 bits of entropy.
func randomSecret() (string, error) {
	raw := make([]byte, secretRandomBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("read random bytes: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}
