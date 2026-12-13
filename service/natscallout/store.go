// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"fmt"

	db "corbie.sh/store/postgres/gen"
)

// CredentialQuerier is the narrow database surface the store needs. Keeping it
// narrow means the authorization path cannot accidentally start reading
// unrelated listener state.
type CredentialQuerier interface {
	ListListenerCredentialNotificationCandidatesByUsername(ctx context.Context, username string) ([]db.ListListenerCredentialNotificationCandidatesByUsernameRow, error)
}

// DBStore reads listener credential candidates from the control-plane schema. It performs no
// verification: hashing and the admit/refuse decision belong to the verifier so
// there is exactly one implementation of the rule.
type DBStore struct {
	queries CredentialQuerier
}

// NewDBStore returns a store backed by the control-plane queries.
func NewDBStore(queries CredentialQuerier) (*DBStore, error) {
	if queries == nil {
		return nil, fmt.Errorf("nats auth callout: querier is required")
	}
	return &DBStore{queries: queries}, nil
}

// ListListenerCredentialsByUsername implements Store.
func (s *DBStore) ListListenerCredentialsByUsername(ctx context.Context, prefix string) ([]CredentialCandidate, error) {
	rows, err := s.queries.ListListenerCredentialNotificationCandidatesByUsername(ctx, prefix)
	if err != nil {
		return nil, fmt.Errorf("nats auth callout: list notification listener credentials: %w", err)
	}

	candidates := make([]CredentialCandidate, 0, len(rows))
	for _, row := range rows {
		// A listener type outside the two known values cannot be authorized:
		// skipping it is what keeps an unknown future type from inheriting
		// notification access by default.
		switch row.ListenerType {
		case ListenerTypeSubmission, ListenerTypeMTA:
		default:
			continue
		}
		candidates = append(candidates, CredentialCandidate{
			SecretHash:           row.SecretHash,
			TenantID:             row.TenantID.String(),
			ListenerID:           row.ListenerID.String(),
			ListenerType:         row.ListenerType,
			NotificationsEnabled: row.NotificationsEnabled,
		})
	}
	return candidates, nil
}
