// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"
	"unicode"
	"unicode/utf8"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/api/gen"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// IdentityErrors is the table that answers identity's refusals.
var IdentityErrors = []Mapping{
	{Err: identity.ErrUnauthenticated, Status: http.StatusUnauthorized, Code: "authentication_required", Detail: "a valid bearer token is required"},
	{Err: identity.ErrForbidden, Status: http.StatusForbidden, Code: "forbidden", Detail: "the credential does not allow this operation"},
	{Err: identity.ErrNoWorkspace, Status: http.StatusNotFound, Code: "tenant_not_found", Detail: "tenant not found"},
}

// AuthStore is what authorization reads beyond sessions. *db.Queries implements it.
type AuthStore interface {
	GetTenantBySlug(ctx context.Context, slug string) (db.Tenant, error)
	GetMemberRole(ctx context.Context, arg db.GetMemberRoleParams) (string, error)
	GetAPITokenByHash(ctx context.Context, tokenHash []byte) (db.ApiToken, error)
	TouchAPIToken(ctx context.Context, id uuid.UUID) error
}

// Policy is an operation's authorization rules, independent of which generated contract names it.
// Core builds it from its own ogen policy table; a cloud extension builds it from the cloud table
// and calls Authorize through the same implementation.
type Policy struct {
	TenantBound  bool
	UserBound    bool
	PlatformOnly bool
	Public       bool
	Scopes       []string
}

// Authorizer is the generated server's security handler. It resolves a bearer token to a principal
// and decides, from the contract's policy for the operation, whether that principal may call it:
//
//   - a platform-only operation needs a platform administrator's session;
//   - a user-bound operation needs a session;
//   - a tenant-bound operation needs a member's session or one of the workspace's API tokens, with
//     every scope the operation requires.
//
// The workspace a tenant-bound operation names is checked here, and the database queries that
// follow still filter by it.
type Authorizer struct {
	sessions *identity.Sessions
	apps     *identity.AppTokens
	store    AuthStore
	logger   *slog.Logger
	now      func() time.Time
}

// NewAuthorizer returns the Authorizer; now, which decides API and app token expiry, defaults to
// time.Now. A nil apps leaves connected-app tokens refused, which is what a control plane without
// connected apps does.
func NewAuthorizer(sessions *identity.Sessions, apps *identity.AppTokens, store AuthStore, logger *slog.Logger, now func() time.Time) (*Authorizer, error) {
	if sessions == nil || store == nil || logger == nil {
		return nil, errors.New("api: sessions, store, and logger are required")
	}
	if now == nil {
		now = time.Now
	}
	return &Authorizer{sessions: sessions, apps: apps, store: store, logger: logger, now: now}, nil
}

// HandleBearerAuth authorizes one operation and puts the principal in the context.
func (a *Authorizer) HandleBearerAuth(ctx context.Context, operation string, auth gen.BearerAuth) (context.Context, error) {
	policy, ok := gen.OperationPolicies[OperationID(operation)]
	if !ok || policy.Public {
		// The generated server only asks about operations that declare bearer authentication; one
		// the policy table lacks or calls public is a contract fault, refused.
		return nil, fmt.Errorf("%w: %s has no authenticated policy", identity.ErrForbidden, operation)
	}
	return a.Authorize(ctx, operation, Policy{
		TenantBound: policy.TenantBound, UserBound: policy.UserBound,
		PlatformOnly: policy.PlatformOnly, Scopes: policy.Scopes,
	}, auth.Token)
}

// Authorize resolves token under one operation's policy. A cloud extension uses it for its own
// generated security handler, so there is one authorization implementation.
func (a *Authorizer) Authorize(ctx context.Context, operation string, policy Policy, token string) (context.Context, error) {
	if policy.Public {
		return ctx, nil
	}
	var (
		p   identity.Principal
		err error
	)
	switch {
	case identity.HasPrefix(token, identity.PrefixSession):
		p, err = a.human(ctx, policy, token)
	case identity.HasPrefix(token, identity.PrefixAPIToken):
		p, err = a.machine(ctx, policy, token)
	default:
		p, err = a.app(ctx, policy, token)
	}
	if err != nil {
		a.refused(ctx, operation, err)
		return nil, err
	}
	return identity.WithPrincipal(ctx, p), nil
}

// human authorizes a session.
func (a *Authorizer) human(ctx context.Context, policy Policy, token string) (identity.Principal, error) {
	session, err := a.sessions.Authenticate(ctx, token)
	if err != nil {
		return identity.Principal{}, err
	}
	p := identity.Principal{
		Kind: identity.Human, UserID: session.UserID, SessionID: session.ID,
		IdentityID: session.IdentityID, IdentityKind: session.IdentityKind, PlatformAdmin: session.PlatformAdmin,
	}
	switch {
	case policy.UserBound:
		return p, nil
	case policy.PlatformOnly:
		if !session.PlatformAdmin {
			return identity.Principal{}, identity.ErrForbidden
		}
		p.Scopes = []string{identity.PlatformAdminScope}
		return p, nil
	case policy.TenantBound:
		return a.member(ctx, policy, p)
	}
	return identity.Principal{}, identity.ErrForbidden
}

// member checks that the session's user belongs to the operation's workspace, with its scopes.
// Platform administrators are members like anyone else here.
func (a *Authorizer) member(ctx context.Context, policy Policy, p identity.Principal) (identity.Principal, error) {
	workspace, err := a.workspace(ctx)
	if err != nil {
		return identity.Principal{}, err
	}
	role, err := a.store.GetMemberRole(ctx, db.GetMemberRoleParams{TenantID: workspace.ID, UserID: p.UserID})
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Principal{}, identity.ErrNoWorkspace
	}
	if err != nil {
		return identity.Principal{}, fmt.Errorf("api: read membership: %w", err)
	}
	p.TenantID, p.Role, p.Scopes = workspace.ID, identity.Role(role), identity.Scopes(identity.Role(role))
	if !identity.Covers(p.Scopes, policy.Scopes) {
		return identity.Principal{}, identity.ErrForbidden
	}
	return p, nil
}

// machine authorizes an API token: only on its own workspace's operations, within its
// scopes, and while it is neither revoked nor expired.
func (a *Authorizer) machine(ctx context.Context, policy Policy, token string) (identity.Principal, error) {
	row, err := a.store.GetAPITokenByHash(ctx, identity.HashToken(token))
	if errors.Is(err, pgx.ErrNoRows) {
		return identity.Principal{}, identity.ErrUnauthenticated
	}
	if err != nil {
		return identity.Principal{}, fmt.Errorf("api: read API token: %w", err)
	}
	if row.RevokedAt.Valid || (row.ExpiresAt.Valid && !a.now().Before(row.ExpiresAt.Time)) {
		return identity.Principal{}, identity.ErrUnauthenticated
	}
	if !policy.TenantBound {
		return identity.Principal{}, identity.ErrForbidden
	}
	workspace, err := a.workspace(ctx)
	if err != nil {
		return identity.Principal{}, err
	}
	if workspace.ID != row.TenantID {
		return identity.Principal{}, identity.ErrNoWorkspace
	}
	if !identity.Covers(row.Scopes, policy.Scopes) {
		return identity.Principal{}, identity.ErrForbidden
	}
	if err := a.store.TouchAPIToken(ctx, row.ID); err != nil {
		return identity.Principal{}, fmt.Errorf("api: touch API token: %w", err)
	}
	return identity.Principal{Kind: identity.Machine, TokenID: row.ID, TenantID: row.TenantID, Scopes: row.Scopes}, nil
}

// app authorizes a connected app's access token: only on its own workspace's operations, with the
// intersection of the approving member's current scopes and the installation's granted scopes. A
// revoked installation, a suspended client, or a removed membership all fail in Authenticate.
func (a *Authorizer) app(ctx context.Context, policy Policy, token string) (identity.Principal, error) {
	if a.apps == nil || !policy.TenantBound {
		return identity.Principal{}, identity.ErrUnauthenticated
	}
	p, err := a.apps.Authenticate(ctx, token)
	if err != nil {
		return identity.Principal{}, err
	}
	workspace, err := a.workspace(ctx)
	if err != nil {
		return identity.Principal{}, err
	}
	if workspace.ID != p.TenantID {
		return identity.Principal{}, identity.ErrNoWorkspace
	}
	if !identity.Covers(p.Scopes, policy.Scopes) {
		return identity.Principal{}, identity.ErrForbidden
	}
	return p, nil
}

// workspace reads the workspace the operation's path names.
func (a *Authorizer) workspace(ctx context.Context) (db.Tenant, error) {
	route, _ := RouteFromContext(ctx)
	slug := route.PathValues["slug"]
	if slug == "" {
		return db.Tenant{}, identity.ErrNoWorkspace
	}
	workspace, err := a.store.GetTenantBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Tenant{}, identity.ErrNoWorkspace
	}
	if err != nil {
		return db.Tenant{}, fmt.Errorf("api: read workspace: %w", err)
	}
	return workspace, nil
}

// refused logs why an operation was refused; the caller learns only the mapped problem.
func (a *Authorizer) refused(ctx context.Context, operation string, err error) {
	level := slog.LevelInfo
	if !errors.Is(err, identity.ErrUnauthenticated) && !errors.Is(err, identity.ErrForbidden) && !errors.Is(err, identity.ErrNoWorkspace) {
		level = slog.LevelError
	}
	telemetry.LoggerWithTrace(a.logger, ctx).Log(ctx, level, "operation refused", "operation", operation, "err", err)
}

// OperationID is the contract's operationId for a generated operation name, which ogen forms by
// capitalizing the operationId's first letter.
func OperationID(name gen.OperationName) string {
	return OperationIDName(name)
}

// OperationIDName lowercases the first rune of an ogen operation name. A second generated contract
// uses it so both APIs derive the operationId from the name the same way.
func OperationIDName(name string) string {
	r, size := utf8.DecodeRuneInString(name)
	return string(unicode.ToLower(r)) + name[size:]
}
