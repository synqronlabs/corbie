// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package apitoken is the control plane's API token resource: a workspace's tokens for machines.
// A token belongs to the workspace, not to the member who created it, and is stored only as a hash
// (docs/concepts/identity/api-tokens-and-scopes.md).
package apitoken

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// maxName is the longest token name the store keeps.
const maxName = 100

// ErrNotFound is a token the workspace does not have, or has revoked.
var ErrNotFound = errors.New("apitoken: not found")

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "api_token_not_found", Detail: "API token not found"},
}

// Store is what the list reads. *db.Queries implements it.
type Store interface {
	ListAPITokensPage(ctx context.Context, arg db.ListAPITokensPageParams) ([]db.ApiToken, error)
}

// Service holds the token operations.
type Service struct {
	store Store
	tx    api.TxRunner
	now   func() time.Time
}

// Options are what a Service is built from. Store and Tx are required.
type Options struct {
	Store Store
	Tx    api.TxRunner
	Now   func() time.Time
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("apitoken: store and transactions are required")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Service{store: opts.Store, tx: opts.Tx, now: now}, nil
}

// Request is a new token's name, scopes, and optional expiry.
type Request struct {
	Name      string
	Scopes    []string
	ExpiresAt *time.Time
}

// Create issues a token for the workspace and returns its bearer value, shown once. Its scopes must
// be among the creator's own, so a token never grants more than the member who made it has.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, creator identity.Principal, req Request) (string, db.ApiToken, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > maxName {
		return "", db.ApiToken{}, api.Invalid("name must be 1 to 100 characters",
			api.FieldError{Pointer: "/name", Code: "invalid", Detail: "name must be 1 to 100 characters"})
	}
	scopes := slices.Clone(req.Scopes)
	slices.Sort(scopes)
	scopes = slices.Compact(scopes)
	if len(scopes) == 0 || !identity.Covers(creator.Scopes, scopes) {
		return "", db.ApiToken{}, api.Invalid("scopes must be among your own scopes in this workspace",
			api.FieldError{Pointer: "/scopes", Code: "invalid", Detail: "scopes must be among your own scopes in this workspace"})
	}
	params := db.CreateAPITokenParams{TenantID: t.ID, Name: name, Scopes: scopes}
	if req.ExpiresAt != nil {
		if !req.ExpiresAt.After(s.now()) {
			return "", db.ApiToken{}, api.Invalid("expires_at must be in the future",
				api.FieldError{Pointer: "/expires_at", Code: "invalid", Detail: "expires_at must be in the future"})
		}
		params.ExpiresAt = pgtype.Timestamptz{Time: req.ExpiresAt.UTC(), Valid: true}
	}
	if creator.Kind == identity.Human {
		params.CreatedBy = &creator.UserID
	}
	token, hash, err := identity.NewToken(identity.PrefixAPIToken)
	if err != nil {
		return "", db.ApiToken{}, err
	}
	params.TokenHash = hash
	var row db.ApiToken
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		if row, err = q.CreateAPIToken(ctx, params); err != nil {
			return fmt.Errorf("apitoken: create: %w", err)
		}
		actorID, actorKind := identity.AuditActor(creator)
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &t.ID, ActorID: actorID, ActorKind: actorKind,
			Action: "api_token.create", ResourceType: "api_token", ResourceID: row.ID.String(), Status: "success",
			Details: map[string]any{"name": row.Name, "scopes": row.Scopes},
		})
	})
	if err != nil {
		return "", db.ApiToken{}, err
	}
	return token, row, nil
}

// List returns one page of the workspace's tokens that are not revoked, newest first: page.Limit
// rows, for api.Paginate; the cursor is the creation time and the ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, page api.Page) ([]db.ApiToken, error) {
	params := db.ListAPITokensPageParams{TenantID: t.ID, RowLimit: page.Limit()}
	if page.HasCursor() {
		created, err := time.Parse(time.RFC3339Nano, page.Cursor[0])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		after, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterCreatedAt, params.AfterID = true, pgtype.Timestamptz{Time: created, Valid: true}, after
	}
	rows, err := s.store.ListAPITokensPage(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("apitoken: list: %w", err)
	}
	return rows, nil
}

// Cursor is a token's place in the list.
func Cursor(row db.ApiToken) []string {
	return []string{row.CreatedAt.UTC().Format(time.RFC3339Nano), row.ID.String()}
}

// Revoke ends the workspace's token; its next request is refused.
func (s *Service) Revoke(ctx context.Context, t tenant.Tenant, actor identity.Principal, id uuid.UUID) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		n, err := q.RevokeAPIToken(ctx, db.RevokeAPITokenParams{TenantID: t.ID, ID: id})
		if err != nil {
			return fmt.Errorf("apitoken: revoke: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		actorID, actorKind := identity.AuditActor(actor)
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &t.ID, ActorID: actorID, ActorKind: actorKind,
			Action: "api_token.revoke", ResourceType: "api_token", ResourceID: id.String(), Status: "success",
		})
	})
}
