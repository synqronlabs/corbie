package relay

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// stagedCleanupDelay is how long the credentials of a relay row that may never commit are kept:
// long enough that a request which dies mid-write cannot lose a version a reader holds, short
// enough that an orphan does not linger.
const stagedCleanupDelay = 15 * time.Minute

// relayResourceKind is the resource kind a relay's credentials carry in the secret cleanup table.
const relayResourceKind = "smtp_relay"

// Store is what the relay operations read and write. *db.Queries implements it.
type Store interface {
	LockTenantForSMTPRelayCreate(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	CreateSMTPRelay(ctx context.Context, arg db.CreateSMTPRelayParams) (db.SmtpRelay, error)
	GetSMTPRelayByTenant(ctx context.Context, arg db.GetSMTPRelayByTenantParams) (db.SmtpRelay, error)
	GetSMTPRelayByTenantForUpdate(ctx context.Context, arg db.GetSMTPRelayByTenantForUpdateParams) (db.SmtpRelay, error)
	GetSMTPRelayByRef(ctx context.Context, arg db.GetSMTPRelayByRefParams) (db.SmtpRelay, error)
	ListSMTPRelaysByTenant(ctx context.Context, arg db.ListSMTPRelaysByTenantParams) ([]db.SmtpRelay, error)
	ListSMTPRelaysByTenantReverse(ctx context.Context, arg db.ListSMTPRelaysByTenantReverseParams) ([]db.SmtpRelay, error)
	MarkSMTPRelaySecretReady(ctx context.Context, arg db.MarkSMTPRelaySecretReadyParams) (db.SmtpRelay, error)
	UpdateSMTPRelayByTenant(ctx context.Context, arg db.UpdateSMTPRelayByTenantParams) (db.SmtpRelay, error)
	SetSMTPRelayActiveByTenant(ctx context.Context, arg db.SetSMTPRelayActiveByTenantParams) (db.SmtpRelay, error)
	DeleteSMTPRelayByTenant(ctx context.Context, arg db.DeleteSMTPRelayByTenantParams) (db.SmtpRelay, error)
	EnqueueSecretCleanup(ctx context.Context, arg db.EnqueueSecretCleanupParams) error
	CancelSecretCleanup(ctx context.Context, vaultPath string) error
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
}

// SecretStore keeps a relay's endpoint and credentials in OpenBao. Every write lands at its own
// reference so an update never overwrites a version a reader still holds.
// *secrets.VaultTenantResourceSecretStore implements it.
type SecretStore interface {
	// PutSMTPRelay writes secret at ref and returns the versioned reference the relay row must
	// keep.
	PutSMTPRelay(ctx context.Context, tenantID uuid.UUID, ref string, secret secrets.SMTPRelaySecret) (string, error)
	// GetSMTPRelay reads the credentials a reference names.
	GetSMTPRelay(ctx context.Context, tenantID uuid.UUID, ref string) (secrets.SMTPRelaySecret, error)
	// DeleteSMTPRelay removes every version of the credentials a reference names.
	DeleteSMTPRelay(ctx context.Context, tenantID uuid.UUID, ref string) error
}

// Options are what a Service is built from. Every field is required.
type Options struct {
	Store   Store
	Tx      api.TxRunner
	Secrets SecretStore
	Logger  *slog.Logger
}

// Service holds the relay operations.
type Service struct {
	store   Store
	tx      api.TxRunner
	secrets SecretStore
	logger  *slog.Logger
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil || opts.Secrets == nil || opts.Logger == nil {
		return nil, errors.New("relay: store, transactions, secret store, and logger are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx, secrets: opts.Secrets, logger: opts.Logger}, nil
}

// Get returns the workspace's relay.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.SmtpRelay, error) {
	relay, err := s.store.GetSMTPRelayByTenant(ctx, db.GetSMTPRelayByTenantParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SmtpRelay{}, ErrNotFound
	}
	if err != nil {
		return db.SmtpRelay{}, fmt.Errorf("relay: read: %w", err)
	}
	return relay, nil
}

// GetByRef returns the workspace's relay by its reference, the name a routing script uses.
func (s *Service) GetByRef(ctx context.Context, t tenant.Tenant, ref string) (db.SmtpRelay, error) {
	relay, err := s.store.GetSMTPRelayByRef(ctx, db.GetSMTPRelayByRefParams{TenantID: t.ID, RelayRef: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SmtpRelay{}, ErrNotFound
	}
	if err != nil {
		return db.SmtpRelay{}, fmt.Errorf("relay: read by reference: %w", err)
	}
	return relay, nil
}

func (s *Service) log(ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(s.logger, ctx)
}
