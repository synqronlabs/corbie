package autoreply

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/mail/autoreplytmpl"
	db "corbie.sh/store/postgres/gen"
)

// maxTemplateBytes is the largest stored template the contract accepts, measured over the subject,
// bodies, and encoded headers.
const maxTemplateBytes = 1 << 20

// Store is what the auto-reply operations read and write. *db.Queries implements it.
type Store interface {
	LockTenantForAutoReplyTemplateCreate(ctx context.Context, id uuid.UUID) (uuid.UUID, error)
	CreateAutoReplyTemplate(ctx context.Context, arg db.CreateAutoReplyTemplateParams) (db.AutoReplyTemplate, error)
	GetAutoReplyTemplateByRef(ctx context.Context, arg db.GetAutoReplyTemplateByRefParams) (db.AutoReplyTemplate, error)
	GetAutoReplyTemplateByTenant(ctx context.Context, arg db.GetAutoReplyTemplateByTenantParams) (db.AutoReplyTemplate, error)
	UpdateAutoReplyTemplateByTenant(ctx context.Context, arg db.UpdateAutoReplyTemplateByTenantParams) (db.AutoReplyTemplate, error)
	SetAutoReplyTemplateActiveByTenant(ctx context.Context, arg db.SetAutoReplyTemplateActiveByTenantParams) (db.AutoReplyTemplate, error)
	DeleteAutoReplyTemplateByTenant(ctx context.Context, arg db.DeleteAutoReplyTemplateByTenantParams) (db.AutoReplyTemplate, error)
	ListAutoReplyTemplatesByTenant(ctx context.Context, arg db.ListAutoReplyTemplatesByTenantParams) ([]db.AutoReplyTemplate, error)
	ListAutoReplyTemplatesByTenantReverse(ctx context.Context, arg db.ListAutoReplyTemplatesByTenantReverseParams) ([]db.AutoReplyTemplate, error)
	ListDomainSendingReadinessByTenant(ctx context.Context, tenantID uuid.UUID) ([]db.ListDomainSendingReadinessByTenantRow, error)
	GetDomainByName(ctx context.Context, arg db.GetDomainByNameParams) (db.Domain, error)
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
}

// Service holds the auto-reply template operations.
type Service struct {
	store Store
	tx    api.TxRunner
}

// NewService checks the dependencies and returns the Service.
func NewService(store Store, tx api.TxRunner) (*Service, error) {
	if store == nil || tx == nil {
		return nil, errors.New("autoreply: store and transactions are required")
	}
	return &Service{store: store, tx: tx}, nil
}

// Content is the writable content of a template. A nil body is absent; an empty one is absent too.
type Content struct {
	DisplayName string
	FromAddress string
	Subject     string
	TextBody    *string
	HTMLBody    *string
	Headers     []autoreplytmpl.Header
}

// CreateInput is a template to create: its immutable reference and its content.
type CreateInput struct {
	TemplateRef string
	Content
}

// Template is a stored template with the content summary a list or read shows and whether its
// sender address can send now.
type Template struct {
	Row             db.AutoReplyTemplate
	Summary         ContentSummary
	SenderReadiness Readiness
}

// Create stores a template for the workspace after validation and the quota check. The reference is
// immutable once stored, and active state is independent of creation.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, in CreateInput) (Template, error) {
	ref, err := api.ResourceRef("template_ref", in.TemplateRef)
	if err != nil {
		return Template{}, err
	}
	content, headers, err := normalizeContent(in.Content)
	if err != nil {
		return Template{}, err
	}
	params := db.CreateAutoReplyTemplateParams{
		TenantID: t.ID, TemplateRef: ref, DisplayName: content.DisplayName,
		FromAddress: content.FromAddress, Subject: content.Subject,
		TextBody: content.TextBody, HtmlBody: content.HTMLBody, Column8: headers,
	}
	var row db.AutoReplyTemplate
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		row, err = createInTx(ctx, q, params)
		return err
	})
	if err != nil {
		return Template{}, err
	}
	return s.describeRow(ctx, t.ID, row)
}

// createInTx locks the workspace so two creates cannot both pass the quota, refuses a reference the
// workspace already uses, and inserts.
func createInTx(ctx context.Context, q db.Querier, params db.CreateAutoReplyTemplateParams) (db.AutoReplyTemplate, error) {
	if _, err := q.LockTenantForAutoReplyTemplateCreate(ctx, params.TenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.AutoReplyTemplate{}, tenant.ErrNotFound
		}
		return db.AutoReplyTemplate{}, fmt.Errorf("autoreply: lock workspace: %w", err)
	}
	if err := requireUniqueRef(ctx, q, params.TenantID, params.TemplateRef); err != nil {
		return db.AutoReplyTemplate{}, err
	}
	if err := requireQuota(ctx, q, params.TenantID); err != nil {
		return db.AutoReplyTemplate{}, err
	}
	row, err := q.CreateAutoReplyTemplate(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AutoReplyTemplate{}, tenant.ErrNotFound
	}
	if api.IsUniqueViolation(err) {
		return db.AutoReplyTemplate{}, ErrAlreadyExists
	}
	if err != nil {
		return db.AutoReplyTemplate{}, fmt.Errorf("autoreply: insert: %w", err)
	}
	return row, nil
}

// requireUniqueRef refuses a reference that is already stored for the workspace.
func requireUniqueRef(ctx context.Context, q db.Querier, tenantID uuid.UUID, ref string) error {
	_, err := q.GetAutoReplyTemplateByRef(ctx, db.GetAutoReplyTemplateByRefParams{TenantID: tenantID, TemplateRef: ref})
	switch {
	case err == nil:
		return ErrAlreadyExists
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	default:
		return fmt.Errorf("autoreply: check existing reference: %w", err)
	}
}

// quotaReader is what the create quota check reads. *db.Queries and db.Querier implement it.
type quotaReader interface {
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
}

// requireQuota refuses a create that would pass the workspace's effective template limit. A limit
// below zero is unlimited.
func requireQuota(ctx context.Context, q quotaReader, tenantID uuid.UUID) error {
	quotas, err := q.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("autoreply: read quota: %w", err)
	}
	if quotas.MaxAutoReplyTemplates < 0 {
		return nil
	}
	usage, err := q.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("autoreply: read quota usage: %w", err)
	}
	if usage.AutoReplyTemplates+1 > int64(quotas.MaxAutoReplyTemplates) {
		return ErrQuotaExceeded
	}
	return nil
}

// Get returns the workspace's template by ID.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (Template, error) {
	row, err := s.get(ctx, t, id)
	if err != nil {
		return Template{}, err
	}
	return s.describeRow(ctx, t.ID, row)
}

// GetByRef returns the workspace's template by its immutable reference.
func (s *Service) GetByRef(ctx context.Context, t tenant.Tenant, ref string) (Template, error) {
	row, err := s.store.GetAutoReplyTemplateByRef(ctx, db.GetAutoReplyTemplateByRefParams{TenantID: t.ID, TemplateRef: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return Template{}, ErrNotFound
	}
	if err != nil {
		return Template{}, fmt.Errorf("autoreply: read by reference: %w", err)
	}
	return s.describeRow(ctx, t.ID, row)
}

// Content returns the stored subject, bodies, and headers a reply renders, exactly as stored.
func (s *Service) Content(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.AutoReplyTemplate, error) {
	return s.get(ctx, t, id)
}

// Update replaces the writable content of the template. The reference is not writable; a template a
// published script references keeps its from_address.
func (s *Service) Update(ctx context.Context, t tenant.Tenant, id uuid.UUID, in Content) (Template, error) {
	content, headers, err := normalizeContent(in)
	if err != nil {
		return Template{}, err
	}
	row, err := s.store.UpdateAutoReplyTemplateByTenant(ctx, db.UpdateAutoReplyTemplateByTenantParams{
		DisplayName: content.DisplayName, FromAddress: content.FromAddress, Subject: content.Subject,
		TextBody: content.TextBody, HtmlBody: content.HTMLBody, Headers: headers, ID: id, TenantID: t.ID,
	})
	switch {
	case err == nil:
	case constraintOn(err, constraintReferenced):
		return Template{}, ErrReferencedFromAddress
	case errors.Is(err, pgx.ErrNoRows):
		return Template{}, ErrNotFound
	default:
		return Template{}, fmt.Errorf("autoreply: update: %w", err)
	}
	return s.describeRow(ctx, t.ID, row)
}

// SetActive activates or deactivates the template. Activation requires a sender address that can
// send now; a template a published script references cannot be deactivated.
func (s *Service) SetActive(ctx context.Context, t tenant.Tenant, id uuid.UUID, active bool) (Template, error) {
	if active {
		if err := s.requireReadySender(ctx, t, id); err != nil {
			return Template{}, err
		}
	}
	row, err := s.store.SetAutoReplyTemplateActiveByTenant(ctx, db.SetAutoReplyTemplateActiveByTenantParams{
		IsActive: &active, ID: id, TenantID: t.ID,
	})
	switch {
	case err == nil:
	case constraintOn(err, constraintReferenced):
		return Template{}, ErrReferencedDeactivate
	case errors.Is(err, pgx.ErrNoRows):
		return Template{}, ErrNotFound
	default:
		return Template{}, fmt.Errorf("autoreply: set active: %w", err)
	}
	return s.describeRow(ctx, t.ID, row)
}

// Delete removes the template. A template a published script references cannot be deleted.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, id uuid.UUID) error {
	_, err := s.store.DeleteAutoReplyTemplateByTenant(ctx, db.DeleteAutoReplyTemplateByTenantParams{ID: id, TenantID: t.ID})
	switch {
	case err == nil:
		return nil
	case constraintOn(err, constraintReferenced):
		return ErrReferencedDelete
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	default:
		return fmt.Errorf("autoreply: delete: %w", err)
	}
}

// get reads one workspace-scoped template, hiding another workspace's row as missing.
func (s *Service) get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.AutoReplyTemplate, error) {
	row, err := s.store.GetAutoReplyTemplateByTenant(ctx, db.GetAutoReplyTemplateByTenantParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AutoReplyTemplate{}, ErrNotFound
	}
	if err != nil {
		return db.AutoReplyTemplate{}, fmt.Errorf("autoreply: read: %w", err)
	}
	return row, nil
}

// requireReadySender refuses activating a template whose from_address cannot send now.
func (s *Service) requireReadySender(ctx context.Context, t tenant.Tenant, id uuid.UUID) error {
	row, err := s.get(ctx, t, id)
	if err != nil {
		return err
	}
	readiness, err := loadReadiness(ctx, s.store, t.ID, row.FromAddress)
	if err != nil {
		return fmt.Errorf("autoreply: resolve sender readiness: %w", err)
	}
	if !readiness.Ready {
		return readinessError(readiness.Status)
	}
	return nil
}

// describeRow builds the API-facing template from a stored row.
func (s *Service) describeRow(ctx context.Context, tenantID uuid.UUID, row db.AutoReplyTemplate) (Template, error) {
	readiness, err := loadReadiness(ctx, s.store, tenantID, row.FromAddress)
	if err != nil {
		return Template{}, fmt.Errorf("autoreply: resolve sender readiness: %w", err)
	}
	return buildTemplate(row, readiness)
}

// buildTemplate pairs a row with its content summary and sender readiness.
func buildTemplate(row db.AutoReplyTemplate, readiness Readiness) (Template, error) {
	summary, err := summarize(row)
	if err != nil {
		return Template{}, err
	}
	return Template{Row: row, Summary: summary, SenderReadiness: readiness}, nil
}
