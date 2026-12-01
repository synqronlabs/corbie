package webhook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// Store is what the webhook endpoint operations read and write. *db.Queries implements it.
type Store interface {
	LockTenantForWebhookEndpointCreate(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	CreateWebhookEndpoint(ctx context.Context, arg db.CreateWebhookEndpointParams) (db.WebhookEndpoint, error)
	GetWebhookEndpointByTenant(ctx context.Context, arg db.GetWebhookEndpointByTenantParams) (db.WebhookEndpoint, error)
	GetWebhookEndpointByRef(ctx context.Context, arg db.GetWebhookEndpointByRefParams) (db.WebhookEndpoint, error)
	GetWebhookEndpointByTenantForUpdate(ctx context.Context, arg db.GetWebhookEndpointByTenantForUpdateParams) (db.WebhookEndpoint, error)
	ListWebhookEndpointsByTenant(ctx context.Context, arg db.ListWebhookEndpointsByTenantParams) ([]db.WebhookEndpoint, error)
	ListWebhookEndpointsByTenantReverse(ctx context.Context, arg db.ListWebhookEndpointsByTenantReverseParams) ([]db.WebhookEndpoint, error)
	MarkWebhookEndpointSecretReady(ctx context.Context, arg db.MarkWebhookEndpointSecretReadyParams) (db.WebhookEndpoint, error)
	RotateWebhookEndpointSecretByTenant(ctx context.Context, arg db.RotateWebhookEndpointSecretByTenantParams) (db.WebhookEndpoint, error)
	UpdateWebhookEndpointByTenant(ctx context.Context, arg db.UpdateWebhookEndpointByTenantParams) (db.WebhookEndpoint, error)
	SetWebhookEndpointActiveByTenant(ctx context.Context, arg db.SetWebhookEndpointActiveByTenantParams) (db.WebhookEndpoint, error)
	SetWebhookEndpointCredentialByTenant(ctx context.Context, arg db.SetWebhookEndpointCredentialByTenantParams) (db.WebhookEndpoint, error)
	ClearWebhookEndpointCredentialByTenant(ctx context.Context, arg db.ClearWebhookEndpointCredentialByTenantParams) (db.WebhookEndpoint, error)
	DeleteWebhookEndpointByTenant(ctx context.Context, arg db.DeleteWebhookEndpointByTenantParams) (db.WebhookEndpoint, error)
	CountWebhookEndpointReferences(ctx context.Context, arg db.CountWebhookEndpointReferencesParams) (int64, error)
	EnqueueSecretCleanup(ctx context.Context, arg db.EnqueueSecretCleanupParams) error
	CancelSecretCleanup(ctx context.Context, vaultPath string) error
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
}

// Resolver resolves a host name to its addresses. *net.Resolver implements it; a test fakes it so
// target URL validation needs no network.
type Resolver interface {
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Options are what a Service is built from. Store, Tx, Secrets, and Logger are required.
type Options struct {
	Store   Store
	Tx      api.TxRunner
	Secrets SecretStore
	// Resolver resolves a target URL's host during validation; nil is net.DefaultResolver.
	Resolver Resolver
	// AllowPrivate permits an endpoint on a non-public address. Development only.
	AllowPrivate bool
	// Now is the clock staged secret cleanup is scheduled with; nil is time.Now.
	Now    func() time.Time
	Logger *slog.Logger
}

// Service holds the webhook endpoint operations.
type Service struct {
	store        Store
	tx           api.TxRunner
	secrets      SecretStore
	resolver     Resolver
	allowPrivate bool
	now          func() time.Time
	logger       *slog.Logger
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil || opts.Secrets == nil || opts.Logger == nil {
		return nil, errors.New("webhook: store, transactions, secret store, and logger are required")
	}
	s := &Service{
		store: opts.Store, tx: opts.Tx, secrets: opts.Secrets, resolver: opts.Resolver,
		allowPrivate: opts.AllowPrivate, now: opts.Now, logger: opts.Logger,
	}
	if s.resolver == nil {
		s.resolver = net.DefaultResolver
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Issued is an endpoint and the signing secret returned exactly once, by create and by rotation.
type Issued struct {
	Endpoint db.WebhookEndpoint
	Secret   string
}

// CreateInput is a webhook endpoint to create.
type CreateInput struct {
	WebhookRef  string
	DisplayName string
	TargetURL   string
}

// UpdateInput replaces a webhook endpoint's writable configuration.
type UpdateInput struct {
	DisplayName string
	TargetURL   string
}

// CredentialInput is a third-party credential that calls to an endpoint carry as a header instead
// of Corbie's signature.
type CredentialInput struct {
	Header string
	Value  string
}

// Get returns the workspace's webhook endpoint.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.WebhookEndpoint, error) {
	return s.get(ctx, t, id)
}

// GetByRef returns the workspace's webhook endpoint by its reference.
func (s *Service) GetByRef(ctx context.Context, t tenant.Tenant, ref string) (db.WebhookEndpoint, error) {
	row, err := s.store.GetWebhookEndpointByRef(ctx, db.GetWebhookEndpointByRefParams{TenantID: t.ID, WebhookRef: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.WebhookEndpoint{}, ErrNotFound
	}
	if err != nil {
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: read by reference: %w", err)
	}
	return row, nil
}

func (s *Service) get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.WebhookEndpoint, error) {
	row, err := s.store.GetWebhookEndpointByTenant(ctx, db.GetWebhookEndpointByTenantParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.WebhookEndpoint{}, ErrNotFound
	}
	if err != nil {
		return db.WebhookEndpoint{}, fmt.Errorf("webhook: read: %w", err)
	}
	return row, nil
}

// checkUnreferenced refuses a change to an endpoint a published routing script still names.
func (s *Service) checkUnreferenced(ctx context.Context, tenantID uuid.UUID, ref string) error {
	count, err := s.store.CountWebhookEndpointReferences(ctx, db.CountWebhookEndpointReferencesParams{TenantID: tenantID, WebhookRef: ref})
	if err != nil {
		return fmt.Errorf("webhook: count references: %w", err)
	}
	if count > 0 {
		return ErrReferenced
	}
	return nil
}

// discardSecret best-effort removes a Vault entry that a failed write staged.
func (s *Service) discardSecret(ctx context.Context, endpointID uuid.UUID, ref string) {
	if err := s.secrets.DeletePath(ctx, ref); err != nil {
		s.log(ctx).ErrorContext(ctx, "remove an unused webhook endpoint secret", "endpoint_id", endpointID, "err", err)
	}
}

func (s *Service) log(ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(s.logger, ctx)
}
