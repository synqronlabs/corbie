// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// Create adds a webhook endpoint and its signing secret. The secret is returned once, from here and
// from a rotation, and never read back. The workspace is held so two requests cannot both pass its
// endpoint quota.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, in CreateInput) (Issued, error) {
	ref, err := api.ResourceRef("webhook_ref", in.WebhookRef)
	if err != nil {
		return Issued{}, err
	}
	displayName, err := api.DisplayName(in.DisplayName)
	if err != nil {
		return Issued{}, err
	}
	targetURL, err := s.normalizeTargetURL(ctx, in.TargetURL)
	if err != nil {
		return Issued{}, err
	}
	secret, kid, err := generateSigningMaterial()
	if err != nil {
		return Issued{}, fmt.Errorf("webhook: generate signing secret: %w", err)
	}
	endpointID := uuid.New()
	path := signingVersionPath(t.ID, endpointID, uuid.New())
	row, err := s.insert(ctx, t.ID, db.CreateWebhookEndpointParams{
		ID: endpointID, TenantID: t.ID, WebhookRef: ref, DisplayName: displayName,
		TargetUrl: targetURL, SigningKid: kid, VaultPath: path,
	}, path)
	if err != nil {
		return Issued{}, err
	}
	secretRef, err := s.secrets.PutWebhookEndpoint(ctx, t.ID, path, secrets.WebhookEndpointSecret{
		SigningSecret: secret, SigningKID: kid,
	})
	if err != nil {
		s.rollbackCreate(ctx, t.ID, row, false)
		return Issued{}, fmt.Errorf("webhook: store signing secret: %w", err)
	}
	activated, err := s.markSecretReady(ctx, t.ID, row, secretRef, path)
	if err != nil {
		s.rollbackCreate(ctx, t.ID, row, true)
		return Issued{}, err
	}
	return Issued{Endpoint: activated, Secret: secret}, nil
}

// insert creates the endpoint's row and stages its signing-secret path for cleanup, so a create
// that fails after the insert leaves no Vault entry behind unreferenced.
func (s *Service) insert(ctx context.Context, tenantID uuid.UUID, params db.CreateWebhookEndpointParams, path string) (db.WebhookEndpoint, error) {
	var row db.WebhookEndpoint
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.LockTenantForWebhookEndpointCreate(ctx, tenantID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return tenant.ErrNotFound
			}
			return fmt.Errorf("webhook: lock workspace: %w", err)
		}
		if err := checkQuota(ctx, q, tenantID); err != nil {
			return err
		}
		created, err := q.CreateWebhookEndpoint(ctx, params)
		switch {
		case api.IsUniqueViolation(err):
			return ErrAlreadyExists
		case err != nil:
			return fmt.Errorf("webhook: insert: %w", err)
		}
		row = created
		return enqueueCleanup(ctx, q, path, kindSigningSecret, s.now().Add(stagedSecretCleanupDelay))
	})
	if err != nil {
		return db.WebhookEndpoint{}, err
	}
	return row, nil
}

// markSecretReady points the endpoint at the stored secret, makes it active, and keeps the staged
// version rather than letting the cleanup sweep delete it.
func (s *Service) markSecretReady(ctx context.Context, tenantID uuid.UUID, row db.WebhookEndpoint, secretRef, path string) (db.WebhookEndpoint, error) {
	var activated db.WebhookEndpoint
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		ready, err := q.MarkWebhookEndpointSecretReady(ctx, db.MarkWebhookEndpointSecretReadyParams{
			VaultPath: secretRef, ID: row.ID, TenantID: tenantID,
		})
		if err != nil {
			return err
		}
		activated = ready
		return q.CancelSecretCleanup(ctx, path)
	})
	if err != nil {
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: activate: %w", err)
	}
	return activated, nil
}

// rollbackCreate removes what a failed create left: the signing secret when it was written, and the
// row. The cleanup job the insert queued would remove the secret anyway; deleting it now means a
// receiver never sees a secret for an endpoint that does not exist.
func (s *Service) rollbackCreate(ctx context.Context, tenantID uuid.UUID, row db.WebhookEndpoint, secretWritten bool) {
	if secretWritten {
		if err := s.secrets.DeletePath(ctx, row.VaultPath); err != nil {
			s.log(ctx).ErrorContext(ctx, "remove the signing secret of a failed webhook endpoint create",
				"tenant_id", tenantID, "endpoint_id", row.ID, "err", err)
		}
	}
	_, err := s.store.DeleteWebhookEndpointByTenant(ctx, db.DeleteWebhookEndpointByTenantParams{ID: row.ID, TenantID: tenantID})
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.log(ctx).ErrorContext(ctx, "remove a failed webhook endpoint create",
			"tenant_id", tenantID, "endpoint_id", row.ID, "err", err)
	}
}

// generateSigningMaterial draws a signing secret and its key ID. The prefixes are part of the wire
// contract a receiver matches on.
func generateSigningMaterial() (secret, kid string, err error) {
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		return "", "", err
	}
	kidBytes := make([]byte, 16)
	if _, err := rand.Read(kidBytes); err != nil {
		return "", "", err
	}
	return "whsec_" + base64.RawURLEncoding.EncodeToString(secretBytes),
		"whk_" + base64.RawURLEncoding.EncodeToString(kidBytes), nil
}
