package audit

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// Store is what the audit operations read. *db.Queries implements it.
type Store interface {
	ListAuditLogByTenant(ctx context.Context, arg db.ListAuditLogByTenantParams) ([]db.AuditLog, error)
	ListFilteredAuditLogByTenant(ctx context.Context, arg db.ListFilteredAuditLogByTenantParams) ([]db.AuditLog, error)
	ListAuditLogByTenantReverse(ctx context.Context, arg db.ListAuditLogByTenantReverseParams) ([]db.AuditLog, error)
	ListFilteredAuditLogByTenantReverse(ctx context.Context, arg db.ListFilteredAuditLogByTenantReverseParams) ([]db.AuditLog, error)
	ListMTARecipientOutcomesByTenant(ctx context.Context, arg db.ListMTARecipientOutcomesByTenantParams) ([]db.MtaRecipientOutcome, error)
	ListDedicatedIPPoolsByTenant(ctx context.Context, arg db.ListDedicatedIPPoolsByTenantParams) ([]db.ListDedicatedIPPoolsByTenantRow, error)
	SearchTenantResources(ctx context.Context, arg db.SearchTenantResourcesParams) ([]db.SearchTenantResourcesRow, error)
}

// Options are what a Service is built from.
type Options struct {
	Store Store
}

// Service holds the audit operations.
type Service struct {
	store Store
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil {
		return nil, errors.New("audit: store is required")
	}
	return &Service{store: opts.Store}, nil
}

// ListAudit returns one page of the workspace's audit log, newest first: page.Limit rows, for
// api.Paginate. The cursor is the creation time and the ID.
func (s *Service) ListAudit(ctx context.Context, t tenant.Tenant, f Filter, page api.Page) ([]db.AuditLog, error) {
	filter, err := f.validated()
	if err != nil {
		return nil, err
	}
	position, err := parseAuditPosition(page)
	if err != nil {
		return nil, err
	}
	rows, err := s.listAudit(ctx, t, filter, position, page)
	if err != nil {
		return nil, fmt.Errorf("audit: list audit log: %w", err)
	}
	return rows, nil
}

// listAudit reads one page of the audit log in the direction and with the filter the page names.
func (s *Service) listAudit(ctx context.Context, t tenant.Tenant, f auditFilter, position auditPosition, page api.Page) ([]db.AuditLog, error) {
	tenantID, cursor := api.PgUUID(&t.ID), page.HasCursor()
	switch {
	case f.active() && page.Reverse:
		return s.store.ListFilteredAuditLogByTenantReverse(ctx, db.ListFilteredAuditLogByTenantReverseParams{
			TenantID: tenantID, SearchPattern: f.search, ActorKind: f.actorKind, ActorID: f.actorID,
			Action: f.action, ResourceType: f.resourceType, Status: f.status,
			CreatedFrom: f.createdFrom, CreatedTo: f.createdTo,
			HasCursor: cursor, BeforeCreatedAt: position.createdAt, BeforeID: position.id, Limit: page.Limit(),
		})
	case f.active():
		return s.store.ListFilteredAuditLogByTenant(ctx, db.ListFilteredAuditLogByTenantParams{
			TenantID: tenantID, SearchPattern: f.search, ActorKind: f.actorKind, ActorID: f.actorID,
			Action: f.action, ResourceType: f.resourceType, Status: f.status,
			CreatedFrom: f.createdFrom, CreatedTo: f.createdTo,
			HasCursor: cursor, AfterCreatedAt: position.createdAt, AfterID: position.id, Limit: page.Limit(),
		})
	case page.Reverse:
		return s.store.ListAuditLogByTenantReverse(ctx, db.ListAuditLogByTenantReverseParams{
			TenantID: tenantID, HasCursor: cursor,
			BeforeCreatedAt: position.createdAt, BeforeID: position.id, Limit: page.Limit(),
		})
	default:
		return s.store.ListAuditLogByTenant(ctx, db.ListAuditLogByTenantParams{
			TenantID: tenantID, HasCursor: cursor,
			AfterCreatedAt: position.createdAt, AfterID: position.id, Limit: page.Limit(),
		})
	}
}

// ListInboundOutcomes returns one page of the workspace's inbound recipient routing outcomes,
// newest first: page.Limit rows, for api.Paginate. A nil listenerID does not filter.
func (s *Service) ListInboundOutcomes(ctx context.Context, t tenant.Tenant, listenerID *uuid.UUID, page api.Page) ([]db.MtaRecipientOutcome, error) {
	beforeCreatedAt, beforeID, err := parseOutcomeCursor(page)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.ListMTARecipientOutcomesByTenant(ctx, db.ListMTARecipientOutcomesByTenantParams{
		TenantID: t.ID, ListenerID: api.PgUUID(listenerID),
		BeforeCreatedAt: beforeCreatedAt, BeforeID: beforeID, PageSize: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("audit: list inbound routing outcomes: %w", err)
	}
	return rows, nil
}

// ListDedicatedIPPools returns one page of the active dedicated IP pools leased to the workspace,
// in case-insensitive name order: page.Limit rows, for api.Paginate.
func (s *Service) ListDedicatedIPPools(ctx context.Context, t tenant.Tenant, page api.Page) ([]db.ListDedicatedIPPoolsByTenantRow, error) {
	afterName, afterID, err := parsePoolCursor(page)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.ListDedicatedIPPoolsByTenant(ctx, db.ListDedicatedIPPoolsByTenantParams{
		TenantID: t.ID, HasCursor: page.HasCursor(),
		AfterName: afterName, AfterID: afterID, Limit: page.Limit(),
	})
	if err != nil {
		return nil, fmt.Errorf("audit: list dedicated IP pools: %w", err)
	}
	return rows, nil
}

// Search returns one page of the workspace's resources matching query, ranked exact, then prefix,
// then substring: page.Limit rows, for api.Paginate. types is the caller's sorted allow-list; an
// empty one matches nothing.
func (s *Service) Search(ctx context.Context, t tenant.Tenant, query string, types []string, page api.Page) ([]db.SearchTenantResourcesRow, error) {
	query, err := searchQuery(query)
	if err != nil {
		return nil, err
	}
	if len(types) == 0 {
		return nil, nil
	}
	position, err := parseSearchCursor(page)
	if err != nil {
		return nil, err
	}
	rows, err := s.store.SearchTenantResources(ctx, db.SearchTenantResourcesParams{
		HasCursor: page.HasCursor(), AfterRelevance: position.relevance, AfterLabel: position.label,
		AfterResourceType: position.resourceType, AfterResourceID: position.resourceID,
		Limit: page.Limit(), TenantID: t.ID, ResourceTypes: types, Query: strings.ToLower(query),
	})
	if err != nil {
		return nil, fmt.Errorf("audit: search resources: %w", err)
	}
	return rows, nil
}
