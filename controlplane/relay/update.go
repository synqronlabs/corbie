// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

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

// UpdateInput is a relay's new configuration and credentials.
type UpdateInput struct {
	DisplayName string
	Host        string
	Port        int
	Username    string
	Password    string
}

// credentialVersions are the credentials references an update moves between.
type credentialVersions struct {
	// staging is the path the new version is written to, which may still be swept if the row
	// never moves.
	staging string
	// next is the versioned reference the row will hold.
	next string
	// previous is the versioned reference the row holds now.
	previous string
}

// Update replaces the relay's display name, endpoint, and credentials. The new credentials are
// written before the row moves to them, and the version it replaces is removed once no reader can
// still be holding it.
func (s *Service) Update(ctx context.Context, t tenant.Tenant, id uuid.UUID, in UpdateInput) (db.SmtpRelay, error) {
	current, err := s.Get(ctx, t, id)
	if err != nil {
		return db.SmtpRelay{}, err
	}
	conn, err := normalizeConnection(in.DisplayName, in.Host, in.Port, in.Username, in.Password)
	if err != nil {
		return db.SmtpRelay{}, err
	}
	path := secretPath(t.ID, id, uuid.New())
	if err := stageCleanup(ctx, s.store, path, stagedCleanupDelay); err != nil {
		return db.SmtpRelay{}, fmt.Errorf("relay: stage credentials for cleanup: %w", err)
	}
	ref, err := s.secrets.PutSMTPRelay(ctx, t.ID, path, conn.secret)
	if err != nil {
		return db.SmtpRelay{}, fmt.Errorf("relay: write credentials: %w", err)
	}
	updated, err := s.switchTo(ctx, t, id, conn, credentialVersions{
		staging: path, next: ref, previous: current.VaultPath,
	})
	if err != nil {
		s.removeVersion(ctx, t.ID, id, ref)
		return db.SmtpRelay{}, err
	}
	return updated, nil
}

// switchTo moves the relay row to the new credentials version and its configuration, and schedules
// the old version for removal, all in the transaction that holds the row.
func (s *Service) switchTo(ctx context.Context, t tenant.Tenant, id uuid.UUID, conn connection, refs credentialVersions) (db.SmtpRelay, error) {
	var updated db.SmtpRelay
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.GetSMTPRelayByTenantForUpdate(ctx, db.GetSMTPRelayByTenantForUpdateParams{
			ID: id, TenantID: t.ID,
		}); err != nil {
			return err
		}
		var err error
		updated, err = q.UpdateSMTPRelayByTenant(ctx, db.UpdateSMTPRelayByTenantParams{
			DisplayName: conn.displayName, VaultPath: refs.next, ID: id, TenantID: t.ID,
			Host: conn.config.Host, Port: api.Int32(conn.config.Port), Username: conn.config.Username,
			PasswordLength: api.Int32(conn.config.PasswordLength),
		})
		if err != nil {
			return err
		}
		if err := q.CancelSecretCleanup(ctx, refs.staging); err != nil {
			return err
		}
		return cleanupNow(ctx, q, refs.previous)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SmtpRelay{}, ErrNotFound
	}
	if err != nil {
		return db.SmtpRelay{}, fmt.Errorf("relay: update: %w", err)
	}
	return updated, nil
}

// removeVersion drops a credentials version the relay row no longer points at. A failure is logged:
// the staged cleanup removes it later.
func (s *Service) removeVersion(ctx context.Context, tenantID, id uuid.UUID, ref string) {
	if err := s.secrets.DeleteSMTPRelay(ctx, tenantID, ref); err != nil {
		s.log(ctx).ErrorContext(ctx, "remove unused relay credentials version",
			"tenant_id", tenantID, "relay_id", id, "err", err)
	}
}
