package forwarding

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
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/systemmail"
	"corbie.sh/telemetry"
)

// The resource's identity in the system mail queue and in its dedupe keys.
const (
	// resourceType names a forward destination on every mail job about it.
	resourceType = "smtp_forward_destination"
	// mailKind is the system mail kind that asks an address owner to confirm.
	mailKind = string(systemmail.KindForwardingDestinationVerification)
	// mailAttempts is how often the system mail sender tries a verification message.
	mailAttempts = 10
)

// The bounds on verification mail.
const (
	// verificationCooldown is the quiet period between two requests for one destination.
	verificationCooldown = time.Minute
	// verificationWindow and verificationLimit cap a workspace's verification mail, so a
	// routing script cannot turn the platform into a way to mail-bomb one address.
	verificationWindow = time.Hour
	verificationLimit  = 20
)

// Store is what the forwarding operations read outside a transaction. *db.Queries implements it.
type Store interface {
	GetSMTPForwardDestinationByTenant(ctx context.Context, arg db.GetSMTPForwardDestinationByTenantParams) (db.SmtpForwardDestination, error)
	GetSMTPForwardDestinationByRef(ctx context.Context, arg db.GetSMTPForwardDestinationByRefParams) (db.SmtpForwardDestination, error)
	ListSMTPForwardDestinationsByTenant(ctx context.Context, arg db.ListSMTPForwardDestinationsByTenantParams) ([]db.ListSMTPForwardDestinationsByTenantRow, error)
	ListSMTPForwardDestinationsByTenantReverse(ctx context.Context, arg db.ListSMTPForwardDestinationsByTenantReverseParams) ([]db.ListSMTPForwardDestinationsByTenantReverseRow, error)
	GetLatestSystemMailJobByResource(ctx context.Context, arg db.GetLatestSystemMailJobByResourceParams) (db.SystemMailJob, error)
	GetSystemMailJobByTokenHash(ctx context.Context, tokenHash []byte) (db.SystemMailJob, error)
	GetTenantBySlug(ctx context.Context, slug string) (db.Tenant, error)
}

// Options are what a Service is built from. Store, transactions, and a logger are required.
// MailEnabled is false when the installation has no system mail transport: a destination is still
// created, but no verification can be asked for. Clock defaults to time.Now.
type Options struct {
	Store       Store
	Tx          api.TxRunner
	Logger      *slog.Logger
	MailEnabled bool
	Clock       func() time.Time
}

// Service holds the forward destination operations.
type Service struct {
	store       Store
	tx          api.TxRunner
	logger      *slog.Logger
	mailEnabled bool
	now         func() time.Time
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil || opts.Logger == nil {
		return nil, errors.New("forwarding: store, transactions, and logger are required")
	}
	s := &Service{
		store: opts.Store, tx: opts.Tx, logger: opts.Logger,
		mailEnabled: opts.MailEnabled, now: opts.Clock,
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Destination is one forward destination with the state of its latest verification mail.
type Destination struct {
	ID                 uuid.UUID
	TenantID           uuid.UUID
	DestinationRef     string
	DisplayName        string
	EmailAddress       string
	VerificationStatus string
	VerificationMethod *string
	VerifiedAt         *time.Time
	CreatedAt          time.Time
	UpdatedAt          time.Time
	DeliveryStatus     string
	SentAt             *time.Time
}

// Get returns the workspace's destination.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (Destination, error) {
	row, err := s.store.GetSMTPForwardDestinationByTenant(ctx, db.GetSMTPForwardDestinationByTenantParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return Destination{}, ErrNotFound
	}
	if err != nil {
		return Destination{}, fmt.Errorf("forwarding: read: %w", err)
	}
	return s.withDelivery(ctx, fromRow(row))
}

// GetByRef returns the workspace's destination by the reference a routing script names.
func (s *Service) GetByRef(ctx context.Context, t tenant.Tenant, ref string) (Destination, error) {
	row, err := s.store.GetSMTPForwardDestinationByRef(ctx, db.GetSMTPForwardDestinationByRefParams{TenantID: t.ID, DestinationRef: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return Destination{}, ErrNotFound
	}
	if err != nil {
		return Destination{}, fmt.Errorf("forwarding: read by reference: %w", err)
	}
	return s.withDelivery(ctx, fromRow(row))
}

// load returns the destination a completed write left, with the status of its latest mail job.
func (s *Service) load(ctx context.Context, t tenant.Tenant, id uuid.UUID) (Destination, error) {
	return s.Get(ctx, t, id)
}

// withDelivery reads the latest verification mail's status for a destination. A destination with no
// job was never asked to verify, which the API calls unavailable.
func (s *Service) withDelivery(ctx context.Context, destination Destination) (Destination, error) {
	resource, id := resourceType, destination.ID.String()
	latest, err := s.store.GetLatestSystemMailJobByResource(ctx, db.GetLatestSystemMailJobByResourceParams{ResourceType: &resource, ResourceID: &id})
	switch {
	case err == nil:
		destination.DeliveryStatus = deliveryStatus(latest.Status)
		destination.SentAt = api.TimePtr(latest.SentAt)
		destination.CreatedAt = destination.CreatedAt.UTC()
	case errors.Is(err, pgx.ErrNoRows):
		destination.DeliveryStatus = "unavailable"
	default:
		return Destination{}, fmt.Errorf("forwarding: read verification delivery: %w", err)
	}
	return destination, nil
}

// deliveryStatus is a mail job's status in the contract's words. A cancelled reminder was replaced
// by a newer request, which the contract calls superseded.
func deliveryStatus(status string) string {
	if status == "cancelled" {
		return "superseded"
	}
	return status
}

// fromRow types a stored destination.
func fromRow(row db.SmtpForwardDestination) Destination {
	return Destination{
		ID: row.ID, TenantID: row.TenantID, DestinationRef: row.DestinationRef, DisplayName: row.DisplayName,
		EmailAddress: row.EmailAddress, VerificationStatus: row.VerificationStatus,
		VerificationMethod: row.VerificationMethod, VerifiedAt: api.TimePtr(row.VerifiedAt),
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
	}
}

// fromListRow types a stored destination with the delivery status its list query joined.
func fromListRow(row db.ListSMTPForwardDestinationsByTenantRow) Destination {
	return Destination{
		ID: row.ID, TenantID: row.TenantID, DestinationRef: row.DestinationRef, DisplayName: row.DisplayName,
		EmailAddress: row.EmailAddress, VerificationStatus: row.VerificationStatus,
		VerificationMethod: row.VerificationMethod, VerifiedAt: api.TimePtr(row.VerifiedAt),
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
		DeliveryStatus: deliveryStatus(row.DeliveryStatus), SentAt: api.TimePtr(row.SentAt),
	}
}

// fromReverseRow types a stored destination read by a backwards page.
func fromReverseRow(row db.ListSMTPForwardDestinationsByTenantReverseRow) Destination {
	return Destination{
		ID: row.ID, TenantID: row.TenantID, DestinationRef: row.DestinationRef, DisplayName: row.DisplayName,
		EmailAddress: row.EmailAddress, VerificationStatus: row.VerificationStatus,
		VerificationMethod: row.VerificationMethod, VerifiedAt: api.TimePtr(row.VerifiedAt),
		CreatedAt: row.CreatedAt.UTC(), UpdatedAt: row.UpdatedAt.UTC(),
		DeliveryStatus: deliveryStatus(row.DeliveryStatus), SentAt: api.TimePtr(row.SentAt),
	}
}

func (s *Service) log(ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(s.logger, ctx)
}
