package relay

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// CreateInput is a relay to create.
type CreateInput struct {
	RelayRef    string
	DisplayName string
	Host        string
	Port        int
	Username    string
	Password    string
}

// Create adds a relay to the workspace: the row first, then its credentials, so a failure at either
// step leaves nothing behind. A created relay starts active with the credentials it was given.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, in CreateInput) (db.SmtpRelay, error) {
	ref, err := api.ResourceRef("relay_ref", in.RelayRef)
	if err != nil {
		return db.SmtpRelay{}, err
	}
	displayName, secret, err := normalizeConnection(in.DisplayName, in.Host, in.Port, in.Username, in.Password)
	if err != nil {
		return db.SmtpRelay{}, err
	}
	relayID := uuid.New()
	path := secretPath(t.ID, relayID, uuid.New())
	params := db.CreateSMTPRelayParams{
		ID: relayID, TenantID: t.ID, RelayRef: ref, DisplayName: displayName, VaultPath: path,
	}
	created, err := s.insert(ctx, t, params)
	if err != nil {
		return db.SmtpRelay{}, err
	}
	return s.storeSecret(ctx, t, created, secret)
}

// insert adds the relay row with its staged credentials path, holding the workspace so two creates
// cannot both pass the same limit.
func (s *Service) insert(ctx context.Context, t tenant.Tenant, params db.CreateSMTPRelayParams) (db.SmtpRelay, error) {
	var created db.SmtpRelay
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.LockTenantForSMTPRelayCreate(ctx, t.ID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return tenant.ErrNotFound
			}
			return fmt.Errorf("relay: lock workspace: %w", err)
		}
		if err := checkQuota(ctx, q, t.ID); err != nil {
			return err
		}
		var err error
		created, err = q.CreateSMTPRelay(ctx, params)
		if err != nil {
			if isConstraint(err, constraintRefUnique) {
				return ErrAlreadyExists
			}
			return fmt.Errorf("relay: insert: %w", err)
		}
		return stageCleanup(ctx, q, params.VaultPath, stagedCleanupDelay)
	})
	if err != nil {
		return db.SmtpRelay{}, err
	}
	return created, nil
}

// storeSecret writes the credentials to the row's staged path and moves the row to them. A write
// that fails leaves the row for the staged cleanup; a row update that fails removes the version it
// wrote.
func (s *Service) storeSecret(ctx context.Context, t tenant.Tenant, relay db.SmtpRelay, secret secrets.SMTPRelaySecret) (db.SmtpRelay, error) {
	ref, err := s.secrets.PutSMTPRelay(ctx, t.ID, relay.VaultPath, secret)
	if err != nil {
		s.discard(ctx, relay, false)
		return db.SmtpRelay{}, fmt.Errorf("relay: write credentials: %w", err)
	}
	ready, err := s.markReady(ctx, t.ID, relay.ID, ref, relay.VaultPath)
	if err != nil {
		relay.VaultPath = ref
		s.discard(ctx, relay, true)
		return db.SmtpRelay{}, err
	}
	return ready, nil
}

// markReady points the row at the versioned credentials reference and clears the staged cleanup.
func (s *Service) markReady(ctx context.Context, tenantID, id uuid.UUID, ref, staging string) (db.SmtpRelay, error) {
	var ready db.SmtpRelay
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		ready, err = q.MarkSMTPRelaySecretReady(ctx, db.MarkSMTPRelaySecretReadyParams{
			VaultPath: ref, ID: id, TenantID: tenantID,
		})
		if err != nil {
			return err
		}
		return q.CancelSecretCleanup(ctx, staging)
	})
	if err != nil {
		return db.SmtpRelay{}, fmt.Errorf("relay: store credentials reference: %w", err)
	}
	return ready, nil
}

// discard removes a relay whose create failed. Each failure is logged, never returned: the caller
// already has the cause of the failure.
func (s *Service) discard(ctx context.Context, relay db.SmtpRelay, secretWritten bool) {
	if secretWritten {
		if err := s.secrets.DeleteSMTPRelay(ctx, relay.TenantID, relay.VaultPath); err != nil {
			s.log(ctx).ErrorContext(ctx, "remove relay credentials after a failed create",
				"tenant_id", relay.TenantID, "relay_id", relay.ID, "err", err)
		}
	}
	if _, err := s.store.DeleteSMTPRelayByTenant(ctx, db.DeleteSMTPRelayByTenantParams{
		ID: relay.ID, TenantID: relay.TenantID,
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.log(ctx).ErrorContext(ctx, "remove relay row after a failed create",
			"tenant_id", relay.TenantID, "relay_id", relay.ID, "err", err)
	}
}

// checkQuota refuses a create that would pass the workspace's relay limit. A negative limit is
// unlimited.
func checkQuota(ctx context.Context, q db.Querier, tenantID uuid.UUID) error {
	limits, err := q.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("relay: read quotas: %w", err)
	}
	if limits.MaxSmtpRelays < 0 {
		return nil
	}
	usage, err := q.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("relay: read quota usage: %w", err)
	}
	if usage.SmtpRelays >= int64(limits.MaxSmtpRelays) {
		return ErrQuotaExceeded
	}
	return nil
}
