// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package identity

import (
	"context"
	"errors"
	"fmt"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"

	db "corbie.sh/store/postgres/gen"
)

// The session lifetimes decided with the operator on 2026-11-30.
const (
	DefaultSessionLifetime = 30 * 24 * time.Hour
	DefaultSessionIdle     = 7 * 24 * time.Hour
)

// SessionStore is what sessions are kept in. *db.Queries implements it.
type SessionStore interface {
	CreateAuthSession(ctx context.Context, arg db.CreateAuthSessionParams) (db.AuthSession, error)
	GetAuthSessionByTokenHash(ctx context.Context, tokenHash []byte) (db.GetAuthSessionByTokenHashRow, error)
	TouchAuthSession(ctx context.Context, id uuid.UUID) error
	RevokeAuthSession(ctx context.Context, id uuid.UUID) error
}

// SessionTx runs work inside one transaction. *pgxpool.Pool through the control
// plane's transaction runner implements it; a nil runner keeps the session
// write and skips the audit row, which only tests use.
type SessionTx interface {
	RunInTx(ctx context.Context, fn func(db.Querier) error) error
}

// Sessions issues and checks sessions: each has an absolute lifetime and ends sooner when unused for
// the idle timeout. Revocation takes effect on the next request.
type Sessions struct {
	store    SessionStore
	tx       SessionTx
	lifetime time.Duration
	idle     time.Duration
	now      func() time.Time
}

// NewSessions returns Sessions with the given lifetimes; a zero duration takes the default, and
// now defaults to time.Now. tx, when set, writes the sign-in audit row in the
// same transaction as the session.
func NewSessions(store SessionStore, tx SessionTx, lifetime, idle time.Duration, now func() time.Time) (*Sessions, error) {
	if store == nil {
		return nil, errors.New("identity: a session store is required")
	}
	if lifetime == 0 {
		lifetime = DefaultSessionLifetime
	}
	if idle == 0 {
		idle = DefaultSessionIdle
	}
	if lifetime < 0 || idle < 0 || idle > lifetime {
		return nil, errors.New("identity: session lifetimes must be positive, and idle no longer than the lifetime")
	}
	if now == nil {
		now = time.Now
	}
	return &Sessions{store: store, tx: tx, lifetime: lifetime, idle: idle, now: now}, nil
}

// Session is a checked session.
type Session struct {
	ID            uuid.UUID
	UserID        uuid.UUID
	IdentityID    uuid.UUID
	IdentityKind  string
	PlatformAdmin bool
}

// Create starts a session for the user signed in with the identity and returns its token, shown
// once, and its absolute expiry.
func (s *Sessions) Create(ctx context.Context, userID, identityID uuid.UUID) (string, time.Time, error) {
	token, hash, err := NewToken(PrefixSession)
	if err != nil {
		return "", time.Time{}, err
	}
	expires := s.now().Add(s.lifetime).UTC()
	params := db.CreateAuthSessionParams{TokenHash: hash, UserID: userID, IdentityID: identityID, ExpiresAt: expires}
	if s.tx != nil {
		if err := s.tx.RunInTx(ctx, func(q db.Querier) error {
			row, err := q.CreateAuthSession(ctx, params)
			if err != nil {
				return fmt.Errorf("identity: create session: %w", err)
			}
			return RecordAudit(ctx, q, AuditEvent{
				ActorID: userID.String(), ActorKind: AuditHuman,
				Action: "session.sign_in", ResourceType: "session", ResourceID: row.ID.String(), Status: "success",
				Details: map[string]any{"identity_id": identityID.String()},
			})
		}); err != nil {
			return "", time.Time{}, err
		}
		return token, expires, nil
	}
	if _, err := s.store.CreateAuthSession(ctx, params); err != nil {
		return "", time.Time{}, fmt.Errorf("identity: create session: %w", err)
	}
	return token, expires, nil
}

// Authenticate checks a session token: it must name a session that is not revoked, expired, or
// idle too long, of a user who is not disabled. It moves the idle timeout forward.
func (s *Sessions) Authenticate(ctx context.Context, token string) (Session, error) {
	if !HasPrefix(token, PrefixSession) {
		return Session{}, ErrUnauthenticated
	}
	row, err := s.store.GetAuthSessionByTokenHash(ctx, HashToken(token))
	if errors.Is(err, pgx.ErrNoRows) {
		return Session{}, ErrUnauthenticated
	}
	if err != nil {
		return Session{}, fmt.Errorf("identity: read session: %w", err)
	}
	now := s.now()
	session := row.AuthSession
	switch {
	case session.RevokedAt.Valid,
		!now.Before(session.ExpiresAt),
		now.Sub(session.LastSeenAt) >= s.idle,
		row.UserStatus != "active":
		return Session{}, ErrUnauthenticated
	}
	if err := s.store.TouchAuthSession(ctx, session.ID); err != nil {
		return Session{}, fmt.Errorf("identity: touch session: %w", err)
	}
	return Session{
		ID: session.ID, UserID: session.UserID, IdentityID: session.IdentityID,
		IdentityKind: row.IdentityKind, PlatformAdmin: row.IsPlatformAdmin,
	}, nil
}

// Revoke ends a session.
func (s *Sessions) Revoke(ctx context.Context, id uuid.UUID) error {
	if err := s.store.RevokeAuthSession(ctx, id); err != nil {
		return fmt.Errorf("identity: revoke session: %w", err)
	}
	return nil
}
