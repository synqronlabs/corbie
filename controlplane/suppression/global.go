// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package suppression

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

// CreateGlobal records a platform-wide suppression. A global suppression the platform already has
// is ErrGlobalExists.
func (s *Service) CreateGlobal(ctx context.Context, emailAddress string, reason *string) (db.GlobalSuppressionList, error) {
	parsed, err := normalizeAddress(emailAddress)
	if err != nil {
		return db.GlobalSuppressionList{}, api.Invalid(err.Error())
	}
	reason, err = normalizeGlobalReason(reason)
	if err != nil {
		return db.GlobalSuppressionList{}, api.Invalid(err.Error())
	}
	row, err := s.store.CreateGlobalSuppression(ctx, db.CreateGlobalSuppressionParams{
		EmailAddress: parsed.Address, CanonicalEmailAddress: parsed.Canonical, Reason: reason,
	})
	if api.IsUniqueViolation(err) {
		return db.GlobalSuppressionList{}, ErrGlobalExists
	}
	if err != nil {
		return db.GlobalSuppressionList{}, fmt.Errorf("suppression: create global: %w", err)
	}
	s.project(ctx, nil, row.CanonicalEmailAddress, row.Reason, row.FeedbackCount)
	return row, nil
}

// GetGlobal returns the platform-wide suppression for an address, in any provider-equivalent form.
func (s *Service) GetGlobal(ctx context.Context, emailAddress string) (db.GlobalSuppressionList, error) {
	parsed, err := normalizeExistingAddress(emailAddress)
	if err != nil {
		return db.GlobalSuppressionList{}, err
	}
	row, err := s.store.GetGlobalSuppression(ctx, parsed.Canonical)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.GlobalSuppressionList{}, ErrGlobalNotFound
	}
	if err != nil {
		return db.GlobalSuppressionList{}, fmt.Errorf("suppression: read global: %w", err)
	}
	return row, nil
}

// UpdateGlobal replaces the reason of a global suppression.
func (s *Service) UpdateGlobal(ctx context.Context, emailAddress string, reason *string) (db.GlobalSuppressionList, error) {
	parsed, err := normalizeExistingAddress(emailAddress)
	if err != nil {
		return db.GlobalSuppressionList{}, err
	}
	reason, err = normalizeGlobalReason(reason)
	if err != nil {
		return db.GlobalSuppressionList{}, api.Invalid(err.Error())
	}
	row, err := s.store.UpdateGlobalSuppression(ctx, db.UpdateGlobalSuppressionParams{
		Reason: reason, CanonicalEmailAddress: parsed.Canonical,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.GlobalSuppressionList{}, ErrGlobalNotFound
	}
	if err != nil {
		return db.GlobalSuppressionList{}, fmt.Errorf("suppression: update global: %w", err)
	}
	s.project(ctx, nil, row.CanonicalEmailAddress, row.Reason, row.FeedbackCount)
	return row, nil
}

// DeleteGlobal removes a platform-wide suppression. No workspace row is affected.
func (s *Service) DeleteGlobal(ctx context.Context, emailAddress string) error {
	parsed, err := normalizeExistingAddress(emailAddress)
	if err != nil {
		return err
	}
	_, err = s.store.DeleteGlobalSuppression(ctx, parsed.Canonical)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrGlobalNotFound
	}
	if err != nil {
		return fmt.Errorf("suppression: delete global: %w", err)
	}
	s.unproject(ctx, nil, parsed.Canonical)
	return nil
}
