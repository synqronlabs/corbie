package natscallout

import (
	"context"
	"fmt"

	db "corbie.sh/store/postgres/gen"
)

// APIKeyQuerier is the narrow database surface the store needs. Keeping it
// narrow means the authorization path cannot accidentally start reading
// unrelated listener state.
type APIKeyQuerier interface {
	ListAPIKeyNotificationCandidatesByPrefix(ctx context.Context, keyPrefix string) ([]db.ListAPIKeyNotificationCandidatesByPrefixRow, error)
}

// DBStore reads API-key candidates from the control-plane schema. It performs no
// verification: hashing and the admit/refuse decision belong to the verifier so
// there is exactly one implementation of the rule.
type DBStore struct {
	queries APIKeyQuerier
}

// NewDBStore returns a store backed by the control-plane queries.
func NewDBStore(queries APIKeyQuerier) (*DBStore, error) {
	if queries == nil {
		return nil, fmt.Errorf("nats auth callout: querier is required")
	}
	return &DBStore{queries: queries}, nil
}

// ListAPIKeysByPrefix implements Store.
func (s *DBStore) ListAPIKeysByPrefix(ctx context.Context, prefix string) ([]APIKeyCandidate, error) {
	rows, err := s.queries.ListAPIKeyNotificationCandidatesByPrefix(ctx, prefix)
	if err != nil {
		return nil, fmt.Errorf("nats auth callout: list notification api keys: %w", err)
	}

	candidates := make([]APIKeyCandidate, 0, len(rows))
	for _, row := range rows {
		// A listener type outside the two known values cannot be authorized:
		// skipping it is what keeps an unknown future type from inheriting
		// notification access by default.
		switch row.ListenerType {
		case ListenerTypeSubmission, ListenerTypeMTA:
		default:
			continue
		}
		candidates = append(candidates, APIKeyCandidate{
			KeyHash:              row.KeyHash,
			TenantID:             row.TenantID.String(),
			ListenerID:           row.ListenerID.String(),
			ListenerType:         row.ListenerType,
			NotificationsEnabled: row.NotificationsEnabled,
		})
	}
	return candidates, nil
}
