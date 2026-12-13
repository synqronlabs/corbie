// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/routing/httpcall"
	db "corbie.sh/store/postgres/gen"
)

// defaultCredentialHeader is the contract's default header for a stored credential.
const defaultCredentialHeader = "Authorization"

// SetCredential stores a credential that routing-script calls to the endpoint send as a header, for
// a third-party API that authenticates with a key instead of verifying Corbie's signature. The
// value is written to a new versioned OpenBao entry first and the endpoint is pointed at it under
// its row lock, so a failure at any step leaves the previous credential in force.
func (s *Service) SetCredential(ctx context.Context, t tenant.Tenant, id uuid.UUID, in CredentialInput) (db.WebhookEndpoint, error) {
	header, err := credentialHeader(in.Header, in.Value)
	if err != nil {
		return db.WebhookEndpoint{}, err
	}
	endpoint, err := s.get(ctx, t, id)
	if err != nil {
		return db.WebhookEndpoint{}, err
	}
	path := credentialVersionPath(t.ID, endpoint.ID, uuid.New())
	if err := enqueueCleanup(ctx, s.store, path, kindCredential, s.now().Add(stagedSecretCleanupDelay)); err != nil {
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: stage credential write: %w", err)
	}
	ref, err := s.secrets.PutWebhookEndpointCredential(ctx, t.ID, path, in.Value)
	if err != nil {
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: store credential: %w", err)
	}
	updated, err := s.pointAtCredential(ctx, t.ID, endpoint.ID, header, ref, path)
	if err != nil {
		s.discardSecret(ctx, endpoint.ID, ref)
		return db.WebhookEndpoint{}, err
	}
	return updated, nil
}

// DeleteCredential removes the endpoint's stored credential, so calls are signed again. It is
// idempotent: an endpoint without one is returned unchanged.
func (s *Service) DeleteCredential(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.WebhookEndpoint, error) {
	var updated db.WebhookEndpoint
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := q.GetWebhookEndpointByTenantForUpdate(ctx, db.GetWebhookEndpointByTenantForUpdateParams{ID: id, TenantID: t.ID})
		if err != nil {
			return err
		}
		updated = current
		if current.CredentialVaultPath == nil {
			return nil
		}
		cleared, err := q.ClearWebhookEndpointCredentialByTenant(ctx, db.ClearWebhookEndpointCredentialByTenantParams{ID: id, TenantID: t.ID})
		if err != nil {
			return err
		}
		updated = cleared
		return enqueueCleanup(ctx, q, *current.CredentialVaultPath, kindCredential, s.now())
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.WebhookEndpoint{}, ErrNotFound
	}
	if err != nil {
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: remove credential: %w", err)
	}
	return updated, nil
}

// pointAtCredential points the endpoint at a stored credential version under its row lock and
// queues the version it replaced for deletion.
func (s *Service) pointAtCredential(ctx context.Context, tenantID, endpointID uuid.UUID, header, ref, path string) (db.WebhookEndpoint, error) {
	var updated db.WebhookEndpoint
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := q.GetWebhookEndpointByTenantForUpdate(ctx, db.GetWebhookEndpointByTenantForUpdateParams{ID: endpointID, TenantID: tenantID})
		if err != nil {
			return err
		}
		row, err := q.SetWebhookEndpointCredentialByTenant(ctx, db.SetWebhookEndpointCredentialByTenantParams{
			CredentialHeader: &header, CredentialVaultPath: &ref, ID: endpointID, TenantID: tenantID,
		})
		if err != nil {
			return err
		}
		updated = row
		if err := q.CancelSecretCleanup(ctx, path); err != nil {
			return err
		}
		if current.CredentialVaultPath == nil {
			return nil
		}
		return enqueueCleanup(ctx, q, *current.CredentialVaultPath, kindCredential, s.now())
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.WebhookEndpoint{}, ErrNotFound
	}
	if err != nil {
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: store credential: %w", err)
	}
	return updated, nil
}

// credentialHeader canonicalizes the header a credential is sent as and refuses one that may not
// carry it.
func credentialHeader(name, value string) (string, error) {
	header := http.CanonicalHeaderKey(strings.TrimSpace(name))
	if header == "" {
		header = defaultCredentialHeader
	}
	if err := httpcall.ValidateCredentialHeader(header, value); err != nil {
		return "", api.WithDetail(fmt.Errorf("%w: %w", ErrInvalidCredential, err), "%s", err.Error())
	}
	return header, nil
}
