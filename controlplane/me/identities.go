// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package me

import (
	"context"
	"errors"
	"fmt"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// SignInMethod is one way the signed-in user can sign in. It never carries the issuer, subject, or
// credential.
type SignInMethod struct {
	ID            uuid.UUID
	ProviderKind  string
	Email         *string
	EmailVerified bool
	CreatedAt     time.Time
	LastUsedAt    time.Time
}

// ListSignInMethods returns the signed-in user's methods, oldest first.
func (s *Service) ListSignInMethods(ctx context.Context, p identity.Principal) ([]SignInMethod, error) {
	rows, err := s.store.ListUserIdentities(ctx, p.UserID)
	if err != nil {
		return nil, fmt.Errorf("me: list sign-in methods: %w", err)
	}
	out := make([]SignInMethod, len(rows))
	for i, row := range rows {
		out[i] = SignInMethod{
			ID: row.ID, ProviderKind: row.ProviderKind, Email: row.Email,
			EmailVerified: row.EmailVerified, CreatedAt: row.CreatedAt, LastUsedAt: row.LastSeenAt,
		}
	}
	return out, nil
}

// ErrNoLinker is a service built without sign-in linking, asked to start one.
var ErrNoLinker = errors.New("me: sign-in linking is not configured")

// StartLink returns the provider URL that starts attaching a new method to the signed-in user.
// challenge is the dashboard's S256 PKCE challenge, which FinishLink must answer.
func (s *Service) StartLink(ctx context.Context, p identity.Principal, providerID, returnTo, challenge string) (string, error) {
	if s.linker == nil {
		return "", ErrNoLinker
	}
	return s.linker.StartLink(ctx, providerID, returnTo, challenge, p.UserID)
}

// FinishLink attaches the method a link code names to the signed-in user, who must be the user
// that started the link.
func (s *Service) FinishLink(ctx context.Context, p identity.Principal, code, verifier string) error {
	if s.linker == nil {
		return ErrNoLinker
	}
	_, err := s.linker.FinishLink(ctx, p.UserID, code, verifier)
	return err
}

// RemoveSignInMethod removes one of the signed-in user's methods. It refuses a removal that would
// leave the account with no identity provider, and ends the sessions that method created, through
// the schema's cascade.
func (s *Service) RemoveSignInMethod(ctx context.Context, p identity.Principal, id uuid.UUID) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.LockUser(ctx, p.UserID); errors.Is(err, pgx.ErrNoRows) {
			return identity.ErrUnauthenticated
		} else if err != nil {
			return fmt.Errorf("me: lock user: %w", err)
		}
		method, err := q.GetUserIdentityForUser(ctx, db.GetUserIdentityForUserParams{ID: id, UserID: p.UserID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSignInMethodNotFound
		}
		if err != nil {
			return fmt.Errorf("me: read sign-in method: %w", err)
		}
		providers, err := q.CountOtherIdentityProviders(ctx, db.CountOtherIdentityProvidersParams{
			UserID: p.UserID, ID: id,
		})
		if err != nil {
			return fmt.Errorf("me: count identity providers: %w", err)
		}
		if providers == 0 {
			return ErrLastIdentityProvider
		}
		removed, err := q.DeleteUserIdentity(ctx, db.DeleteUserIdentityParams{ID: id, UserID: p.UserID})
		if err != nil {
			return fmt.Errorf("me: remove sign-in method: %w", err)
		}
		if removed == 0 {
			return ErrSignInMethodNotFound
		}
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			ActorID: p.UserID.String(), ActorKind: identity.AuditHuman,
			Action: "identity.unlink", ResourceType: "user_identity", ResourceID: id.String(), Status: "success",
			Details: map[string]any{"provider_kind": method.ProviderKind},
		})
	})
}
