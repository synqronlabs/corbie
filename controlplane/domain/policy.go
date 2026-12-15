// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package domain

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// listenerTypeSubmission is the listener type a sending-domain policy applies to.
const listenerTypeSubmission = "submission"

// Policy returns the domains the workspace's submission listener may send from.
func (s *Service) Policy(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) ([]db.ListSubmissionListenerDomainGrantsRow, error) {
	if err := s.submissionListener(ctx, t, listenerID); err != nil {
		return nil, err
	}
	return s.grants(ctx, listenerID)
}

// ReplacePolicy replaces the domains the workspace's submission listener may send from. Every
// granted domain must be one of the workspace's domains; a grant of one with sending switched off
// applies once sending is switched on.
func (s *Service) ReplacePolicy(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID, requested []Grant) ([]db.ListSubmissionListenerDomainGrantsRow, error) {
	if err := s.submissionListener(ctx, t, listenerID); err != nil {
		return nil, err
	}
	grants, err := normalizeGrants(requested)
	if err != nil {
		return nil, err
	}
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		if err := lockPolicy(ctx, q, t.ID, listenerID, grants); err != nil {
			return err
		}
		if err := q.DeleteSubmissionListenerDomainGrants(ctx, listenerID); err != nil {
			return fmt.Errorf("domain: delete grants: %w", err)
		}
		for _, grant := range grants {
			if _, err := q.CreateSubmissionListenerDomainGrant(ctx, db.CreateSubmissionListenerDomainGrantParams{
				TenantID: t.ID, ListenerID: listenerID, DomainID: grant.DomainID,
			}); err != nil {
				return fmt.Errorf("domain: insert grant: %w", err)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return s.grants(ctx, listenerID)
}

// lockPolicy locks the listener and every granted domain, and checks again inside the transaction
// that they are the workspace's and fit a policy.
func lockPolicy(ctx context.Context, q db.Querier, tenantID, listenerID uuid.UUID, grants []Grant) error {
	listener, err := q.GetListenerForSendingPolicyUpdate(ctx, listenerID)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && listener.TenantID != tenantID) {
		return ErrListenerNotFound
	}
	if err != nil {
		return fmt.Errorf("domain: lock listener: %w", err)
	}
	if listener.ListenerType != listenerTypeSubmission {
		return ErrNotSubmissionListener
	}
	for _, grant := range grants {
		domain, err := q.GetDomainForSendingPolicyUpdate(ctx, grant.DomainID)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && domain.TenantID != tenantID) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("domain: lock domain: %w", err)
		}
	}
	return nil
}

// ListenerGrants returns one page of the submission listeners that may send from the workspace's
// domain, in listener name order: page.Limit rows, for api.Paginate; the cursor is the listener's
// display name and ID.
func (s *Service) ListenerGrants(ctx context.Context, t tenant.Tenant, domainID uuid.UUID, page api.Page) ([]db.ListDomainSubmissionListenerGrantsRow, error) {
	if _, err := s.Get(ctx, t, domainID); err != nil {
		return nil, err
	}
	params := db.ListDomainSubmissionListenerGrantsParams{DomainID: domainID, TenantID: t.ID, Limit: page.Limit()}
	if page.HasCursor() {
		afterID, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterDisplayName, params.AfterID = true, page.Cursor[0], afterID
	}
	rows, err := s.store.ListDomainSubmissionListenerGrants(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("domain: list listener grants: %w", err)
	}
	return rows, nil
}

// ParseGrantsPage reads a page of a domain's listener grants.
func ParseGrantsPage(t tenant.Tenant, domainID uuid.UUID, size int, token string) (api.Page, error) {
	return api.ParsePage(size, token, t.ID.String()+"/"+domainID.String(), 2, false)
}

// submissionListener checks that the listener is the workspace's and is for submission.
func (s *Service) submissionListener(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID) error {
	listener, err := s.store.GetListenerByTenant(ctx, db.GetListenerByTenantParams{ID: listenerID, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrListenerNotFound
	}
	if err != nil {
		return fmt.Errorf("domain: read listener: %w", err)
	}
	if listener.ListenerType != listenerTypeSubmission {
		return ErrNotSubmissionListener
	}
	return nil
}

func (s *Service) grants(ctx context.Context, listenerID uuid.UUID) ([]db.ListSubmissionListenerDomainGrantsRow, error) {
	rows, err := s.store.ListSubmissionListenerDomainGrants(ctx, listenerID)
	if err != nil {
		return nil, fmt.Errorf("domain: list grants: %w", err)
	}
	return rows, nil
}
