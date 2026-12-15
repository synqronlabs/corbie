// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/quota"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// resourceKind is the secret_cleanup_jobs kind this resource writes.
const resourceKind = "storage_integration"

// stagedSecretCleanupDelay is how long a path a create or rotation is about to write waits before
// its cleanup job may remove it. The job is scheduled before the secret is written, so a crash
// between the two leaves a cleanup behind rather than an orphaned secret.
const stagedSecretCleanupDelay = 15 * time.Minute

// Store is what the storage operations read and write outside a transaction. *db.Queries
// implements it.
type Store interface {
	GetStorageIntegrationByTenant(ctx context.Context, arg db.GetStorageIntegrationByTenantParams) (db.StorageIntegration, error)
	GetStorageIntegrationByRef(ctx context.Context, arg db.GetStorageIntegrationByRefParams) (db.StorageIntegration, error)
	ListStorageIntegrationsByTenant(ctx context.Context, arg db.ListStorageIntegrationsByTenantParams) ([]db.StorageIntegration, error)
	ListStorageIntegrationsByTenantReverse(ctx context.Context, arg db.ListStorageIntegrationsByTenantReverseParams) ([]db.StorageIntegration, error)
	DeleteStorageIntegrationByTenant(ctx context.Context, arg db.DeleteStorageIntegrationByTenantParams) (db.StorageIntegration, error)
	SetStorageIntegrationActiveByTenant(ctx context.Context, arg db.SetStorageIntegrationActiveByTenantParams) (db.StorageIntegration, error)
	EnqueueSecretCleanup(ctx context.Context, arg db.EnqueueSecretCleanupParams) error
}

// SecretStore keeps a storage integration's bucket settings and credentials, normalized, for the
// archive worker; the row keeps the settings as written for reads, and never the secret key.
// *secrets.VaultTenantResourceSecretStore implements it.
type SecretStore interface {
	PutStorageIntegration(ctx context.Context, tenantID uuid.UUID, secretRef string, secret secrets.StorageIntegrationSecret) (string, error)
	GetStorageIntegration(ctx context.Context, tenantID uuid.UUID, secretRef string) (secrets.StorageIntegrationSecret, error)
	DeleteStorageIntegration(ctx context.Context, tenantID uuid.UUID, secretRef string) error
}

// Options are what a Service is built from. Every field is required.
type Options struct {
	Store   Store
	Tx      api.TxRunner
	Secrets SecretStore
	Logger  *slog.Logger
}

// Service holds the storage-integration operations.
type Service struct {
	store   Store
	tx      api.TxRunner
	secrets SecretStore
	logger  *slog.Logger
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil || opts.Secrets == nil || opts.Logger == nil {
		return nil, errors.New("storage: store, transactions, secret store, and logger are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx, secrets: opts.Secrets, logger: opts.Logger}, nil
}

// CreateInput is a storage integration to create.
type CreateInput struct {
	StorageRef string
	Input
}

// Create adds a storage integration to the workspace: the row and a staged cleanup job are written
// in one transaction, the credentials go to OpenBao, and the row is then marked ready and active. A
// failure after the row exists removes it and any secret already written.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, in CreateInput) (db.StorageIntegration, error) {
	storageRef, err := api.ResourceRef("storage_ref", in.StorageRef)
	if err != nil {
		return db.StorageIntegration{}, err
	}
	valid, err := in.validate()
	if err != nil {
		return db.StorageIntegration{}, err
	}
	id := uuid.New()
	staging := versionPath(t.ID, id, uuid.New())
	params := db.CreateStorageIntegrationParams{
		ID: id, TenantID: t.ID, StorageRef: storageRef, DisplayName: valid.displayName, VaultPath: staging,
		BucketName: valid.config.BucketName, Region: valid.config.Region, EndpointUrl: valid.config.EndpointURL,
		ForcePathStyle: valid.config.ForcePathStyle, AccessKey: valid.config.AccessKey,
		SecretKeyLength: api.Int32(valid.config.SecretKeyLength),
	}
	if err := s.insert(ctx, t, params); err != nil {
		return db.StorageIntegration{}, err
	}
	secretRef, err := s.secrets.PutStorageIntegration(ctx, t.ID, staging, valid.secret)
	if err != nil {
		s.discard(ctx, t.ID, id, "")
		return db.StorageIntegration{}, fmt.Errorf("storage: write credentials: %w", err)
	}
	activated, err := s.activate(ctx, t, id, staging, secretRef)
	if err != nil {
		s.discard(ctx, t.ID, id, secretRef)
		return db.StorageIntegration{}, err
	}
	return activated, nil
}

// insert creates the row and schedules the cleanup of the path its secret will be written to.
func (s *Service) insert(ctx context.Context, t tenant.Tenant, params db.CreateStorageIntegrationParams) error {
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.LockTenantForStorageIntegrationCreate(ctx, t.ID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return tenant.ErrNotFound
			}
			return fmt.Errorf("storage: lock workspace: %w", err)
		}
		if err := requireQuota(ctx, q, t.ID); err != nil {
			return err
		}
		if _, err := q.CreateStorageIntegration(ctx, params); err != nil {
			if api.IsUniqueViolation(err) {
				return ErrAlreadyExists
			}
			return fmt.Errorf("storage: insert: %w", err)
		}
		return scheduleCleanup(ctx, q, params.VaultPath, time.Now().UTC().Add(stagedSecretCleanupDelay))
	})
	return err
}

// activate records the written secret's reference and turns a new integration on.
func (s *Service) activate(ctx context.Context, t tenant.Tenant, id uuid.UUID, staging, secretRef string) (db.StorageIntegration, error) {
	var activated db.StorageIntegration
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		row, err := q.MarkStorageIntegrationSecretReady(ctx, db.MarkStorageIntegrationSecretReadyParams{
			VaultPath: secretRef, ID: id, TenantID: t.ID,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("storage: mark ready: %w", err)
		}
		activated = row
		if err := q.CancelSecretCleanup(ctx, staging); err != nil {
			return fmt.Errorf("storage: cancel staged cleanup: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.StorageIntegration{}, err
	}
	return activated, nil
}

// discard removes a create that could not finish: the secret, when one was written, and then the
// row. Both are best effort; the caller reports the original failure.
func (s *Service) discard(ctx context.Context, tenantID, id uuid.UUID, secretRef string) {
	if secretRef != "" {
		s.deleteSecret(ctx, tenantID, id, secretRef)
	}
	if _, err := s.store.DeleteStorageIntegrationByTenant(ctx, db.DeleteStorageIntegrationByTenantParams{ID: id, TenantID: tenantID}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.log(ctx).ErrorContext(ctx, "discard storage integration after a failed create", "tenant_id", tenantID, "integration_id", id, "err", err)
	}
}

// Get returns the workspace's storage integration.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.StorageIntegration, error) {
	row, err := s.store.GetStorageIntegrationByTenant(ctx, db.GetStorageIntegrationByTenantParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.StorageIntegration{}, ErrNotFound
	}
	if err != nil {
		return db.StorageIntegration{}, fmt.Errorf("storage: read: %w", err)
	}
	return row, nil
}

// GetByRef returns the workspace's storage integration with this storage_ref, the lookup the
// archive worker starts from.
func (s *Service) GetByRef(ctx context.Context, t tenant.Tenant, storageRef string) (db.StorageIntegration, error) {
	row, err := s.store.GetStorageIntegrationByRef(ctx, db.GetStorageIntegrationByRefParams{TenantID: t.ID, StorageRef: storageRef})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.StorageIntegration{}, ErrNotFound
	}
	if err != nil {
		return db.StorageIntegration{}, fmt.Errorf("storage: read by ref: %w", err)
	}
	return row, nil
}

// Update replaces the integration's display name, bucket settings, and credentials. The new secret
// is written to a fresh path before the row moves to it, and the old path is then queued for
// removal. When the row has gone, the new secret is removed again.
func (s *Service) Update(ctx context.Context, t tenant.Tenant, id uuid.UUID, in Input) (db.StorageIntegration, error) {
	if _, err := s.Get(ctx, t, id); err != nil {
		return db.StorageIntegration{}, err
	}
	valid, err := in.validate()
	if err != nil {
		return db.StorageIntegration{}, err
	}
	staging := versionPath(t.ID, id, uuid.New())
	if err := s.stage(ctx, staging); err != nil {
		return db.StorageIntegration{}, err
	}
	secretRef, err := s.secrets.PutStorageIntegration(ctx, t.ID, staging, valid.secret)
	if err != nil {
		return db.StorageIntegration{}, fmt.Errorf("storage: write credentials: %w", err)
	}
	updated, err := s.replace(ctx, t, id, valid, staging, secretRef)
	if err != nil {
		s.deleteSecret(ctx, t.ID, id, secretRef)
		return db.StorageIntegration{}, err
	}
	return updated, nil
}

// stage schedules the cleanup of a path a rotation is about to write, before it writes it.
func (s *Service) stage(ctx context.Context, path string) error {
	return scheduleCleanup(ctx, s.store, path, time.Now().UTC().Add(stagedSecretCleanupDelay))
}

// replace moves the row to the new secret and its configuration and queues the old path for
// removal, with the row locked so a concurrent delete cannot lose the old path.
func (s *Service) replace(ctx context.Context, t tenant.Tenant, id uuid.UUID, in checked, staging, secretRef string) (db.StorageIntegration, error) {
	var updated db.StorageIntegration
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := q.GetStorageIntegrationByTenantForUpdate(ctx, db.GetStorageIntegrationByTenantForUpdateParams{ID: id, TenantID: t.ID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("storage: lock: %w", err)
		}
		row, err := q.UpdateStorageIntegrationByTenant(ctx, db.UpdateStorageIntegrationByTenantParams{
			DisplayName: in.displayName, VaultPath: secretRef, ID: id, TenantID: t.ID,
			BucketName: in.config.BucketName, Region: in.config.Region, EndpointUrl: in.config.EndpointURL,
			ForcePathStyle: in.config.ForcePathStyle, AccessKey: in.config.AccessKey,
			SecretKeyLength: api.Int32(in.config.SecretKeyLength),
		})
		if err != nil {
			return fmt.Errorf("storage: update: %w", err)
		}
		updated = row
		if err := q.CancelSecretCleanup(ctx, staging); err != nil {
			return fmt.Errorf("storage: cancel staged cleanup: %w", err)
		}
		return scheduleCleanup(ctx, q, current.VaultPath, time.Now().UTC())
	})
	if err != nil {
		return db.StorageIntegration{}, err
	}
	return updated, nil
}

// SetActive turns a storage integration on or off. The credentials must still be in OpenBao, so a
// row cannot claim an integration the archive worker cannot use.
func (s *Service) SetActive(ctx context.Context, t tenant.Tenant, id uuid.UUID, active bool) (db.StorageIntegration, error) {
	current, err := s.Get(ctx, t, id)
	if err != nil {
		return db.StorageIntegration{}, err
	}
	if _, err := s.secrets.GetStorageIntegration(ctx, t.ID, current.VaultPath); err != nil {
		return db.StorageIntegration{}, fmt.Errorf("storage: read credentials: %w", err)
	}
	row, err := s.store.SetStorageIntegrationActiveByTenant(ctx, db.SetStorageIntegrationActiveByTenantParams{
		IsActive: &active, ID: id, TenantID: t.ID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return db.StorageIntegration{}, ErrNotFound
	case err != nil && constraintOn(err, constraintReferenced):
		return db.StorageIntegration{}, ErrReferencedDeactivate
	case err != nil:
		return db.StorageIntegration{}, fmt.Errorf("storage: set active: %w", err)
	}
	return row, nil
}

// Delete removes the storage integration and queues its credentials for removal, with the row
// locked so the path being cleaned up is the one the row held.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, id uuid.UUID) error {
	if _, err := s.Get(ctx, t, id); err != nil {
		return err
	}
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := q.GetStorageIntegrationByTenantForUpdate(ctx, db.GetStorageIntegrationByTenantForUpdateParams{ID: id, TenantID: t.ID})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("storage: lock: %w", err)
		}
		if _, err := q.DeleteStorageIntegrationByTenant(ctx, db.DeleteStorageIntegrationByTenantParams{ID: id, TenantID: t.ID}); err != nil {
			return fmt.Errorf("storage: delete: %w", err)
		}
		return scheduleCleanup(ctx, q, current.VaultPath, time.Now().UTC())
	})
	if err != nil && constraintOn(err, constraintReferenced) {
		return ErrReferencedDelete
	}
	return err
}

// cleanupQueue queues a secret's removal. *db.Queries and db.Querier implement it.
type cleanupQueue interface {
	EnqueueSecretCleanup(ctx context.Context, arg db.EnqueueSecretCleanupParams) error
}

// scheduleCleanup queues the removal of a Vault path at or after availableAt.
func scheduleCleanup(ctx context.Context, q cleanupQueue, path string, availableAt time.Time) error {
	if err := q.EnqueueSecretCleanup(ctx, db.EnqueueSecretCleanupParams{
		VaultPath: path, ResourceKind: resourceKind, AvailableAt: availableAt,
	}); err != nil {
		return fmt.Errorf("storage: schedule secret cleanup: %w", err)
	}
	return nil
}

// requireQuota refuses a create that would pass the workspace's effective storage integration
// limit.
func requireQuota(ctx context.Context, q db.Querier, tenantID uuid.UUID) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("storage: build quota enforcer: %w", err)
	}
	if err := enforcer.CheckStorageIntegrationCreate(ctx, tenantID); err != nil {
		if quota.IsExceeded(err) {
			return ErrQuotaExceeded
		}
		return fmt.Errorf("storage: check quota: %w", err)
	}
	return nil
}

// versionPath is the Vault path of one version of an integration's secret. Every write gets a fresh
// path so the previous one can be removed after the row has moved on.
func versionPath(tenantID, integrationID, versionID uuid.UUID) string {
	return "tenants/" + tenantID.String() + "/resources/storage-integrations/" + integrationID.String() +
		"/versions/" + versionID.String()
}

func (s *Service) deleteSecret(ctx context.Context, tenantID, id uuid.UUID, ref string) {
	if err := s.secrets.DeleteStorageIntegration(ctx, tenantID, ref); err != nil {
		s.log(ctx).ErrorContext(ctx, "delete unused storage integration secret", "tenant_id", tenantID, "integration_id", id, "err", err)
	}
}

func (s *Service) log(ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(s.logger, ctx)
}
