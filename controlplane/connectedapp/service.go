// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package connectedapp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/zitadel/oidc/v3/pkg/op"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// The token lifetimes decided for connected apps: a short-lived access token
// and a 30-day refresh token that rotates on every use.
const (
	AccessTokenLifetime  = time.Hour
	RefreshTokenLifetime = 30 * 24 * time.Hour
)

// scopeManage is what approving an app requires in the chosen workspace.
const scopeManage = "connected_apps.write"

// clientIDPattern is the public client ID's shape.
var clientIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,200}$`)

// Store is what the resource reads outside a transaction. *db.Queries
// implements it.
type Store interface {
	CreateAppClient(ctx context.Context, arg db.CreateAppClientParams) (db.AppClient, error)
	GetAppClientByClientID(ctx context.Context, clientID string) (db.AppClient, error)
	ListAppClients(ctx context.Context) ([]db.AppClient, error)
	SuspendAppClient(ctx context.Context, clientID string) (int64, error)
	CreateDeviceAuthorization(ctx context.Context, arg db.CreateDeviceAuthorizationParams) (db.AppDeviceAuthorization, error)
	GetDeviceAuthorizationByDeviceCode(ctx context.Context, deviceCodeHash []byte) (db.GetDeviceAuthorizationByDeviceCodeRow, error)
	GetDeviceAuthorizationByUserCode(ctx context.Context, userCodeHash []byte) (db.GetDeviceAuthorizationByUserCodeRow, error)
	ApproveDeviceAuthorization(ctx context.Context, arg db.ApproveDeviceAuthorizationParams) (db.AppDeviceAuthorization, error)
	DenyDeviceAuthorization(ctx context.Context, id uuid.UUID) (int64, error)
	ConsumeDeviceAuthorization(ctx context.Context, id uuid.UUID) (int64, error)
	DeleteExpiredDeviceAuthorizations(ctx context.Context) (int64, error)
	CreateInstallation(ctx context.Context, arg db.CreateInstallationParams) (db.AppInstallation, error)
	GetInstallationByID(ctx context.Context, id uuid.UUID) (db.GetInstallationByIDRow, error)
	ListInstallationsByTenant(ctx context.Context, tenantID uuid.UUID) ([]db.ListInstallationsByTenantRow, error)
	RevokeInstallation(ctx context.Context, arg db.RevokeInstallationParams) (int64, error)
	RevokeInstallationTokens(ctx context.Context, installationID uuid.UUID) error
	CreateAppToken(ctx context.Context, arg db.CreateAppTokenParams) (db.AppToken, error)
	GetAppToken(ctx context.Context, id uuid.UUID) (db.GetAppTokenRow, error)
	GetAppTokenByRefreshHash(ctx context.Context, refreshTokenHash []byte) (db.GetAppTokenByRefreshHashRow, error)
	RotateAppToken(ctx context.Context, arg db.RotateAppTokenParams) (int64, error)
	RevokeAppToken(ctx context.Context, id uuid.UUID) (int64, error)
	GetTenantBySlug(ctx context.Context, slug string) (db.Tenant, error)
	GetMemberRole(ctx context.Context, arg db.GetMemberRoleParams) (string, error)
	ListMembershipsByUser(ctx context.Context, userID uuid.UUID) ([]db.ListMembershipsByUserRow, error)
}

// Service holds the connected-app operations.
type Service struct {
	store   Store
	tx      api.TxRunner
	crypto  op.Crypto
	limiter ClientLimiter
	now     func() time.Time
}

// Options are what a Service is built from. Store, Tx, and Crypto are required.
type Options struct {
	Store  Store
	Tx     api.TxRunner
	Crypto op.Crypto
	// Limiter caps the device flow per client. Nil leaves it to the per-address limits.
	Limiter ClientLimiter
	Now     func() time.Time
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil || opts.Crypto == nil {
		return nil, errors.New("connectedapp: store, transactions, and token encryption are required")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Service{store: opts.Store, tx: opts.Tx, crypto: opts.Crypto, limiter: opts.Limiter, now: now}, nil
}

// Verification is what the consent page shows for one user code.
type Verification struct {
	AppName    string
	UserCode   string
	Scopes     []identity.AppScope
	Workspaces []Workspace
}

// Workspace is a workspace the signed-in member may approve the app in.
type Workspace struct {
	ID   uuid.UUID
	Slug string
	Role identity.Role
}

// Installation is one app approved in one workspace.
type Installation struct {
	ID       uuid.UUID
	AppName  string
	ClientID string
	Scopes   []string
	// Status is "active" or "revoked"; a revoked installation stays listed as history.
	Status     string
	ApprovedAt time.Time
	RevokedAt  *time.Time
	LastUsedAt *time.Time
}

// Decide approves or denies a device authorization for the signed-in member.
type Decide struct {
	UserCode   string
	TenantSlug string
	Scopes     []string
	Approve    bool
}

// Client returns a registered, active app; an unknown or suspended one is
// refused the same way.
func (s *Service) Client(ctx context.Context, clientID string) (db.AppClient, error) {
	app, err := s.store.GetAppClientByClientID(ctx, clientID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.AppClient{}, ErrInvalidClient
	}
	if err != nil {
		return db.AppClient{}, fmt.Errorf("connectedapp: read client: %w", err)
	}
	if app.Status != "active" {
		return db.AppClient{}, ErrInvalidClient
	}
	return app, nil
}

// Verification returns the consent screen for a user code the member typed.
func (s *Service) Verification(ctx context.Context, userID uuid.UUID, code string) (Verification, error) {
	row, err := s.deviceByUserCode(ctx, code)
	if err != nil {
		return Verification{}, err
	}
	if err := s.allowClient(ctx, row.ClientID); err != nil {
		return Verification{}, err
	}
	memberships, err := s.store.ListMembershipsByUser(ctx, userID)
	if err != nil {
		return Verification{}, fmt.Errorf("connectedapp: list memberships: %w", err)
	}
	workspaces := make([]Workspace, len(memberships))
	for i, member := range memberships {
		workspaces[i] = Workspace{ID: member.TenantID, Slug: member.Slug, Role: identity.Role(member.Role)}
	}
	return Verification{
		AppName:    row.DisplayName,
		UserCode:   code,
		Scopes:     describeScopes(row.AppDeviceAuthorization.RequestedScopes),
		Workspaces: workspaces,
	}, nil
}

// Decide records the member's decision. Approval installs the app in the named
// workspace with the scopes the member granted.
func (s *Service) Decide(ctx context.Context, p identity.Principal, d Decide) error {
	row, err := s.deviceByUserCode(ctx, d.UserCode)
	if err != nil {
		return err
	}
	if err := s.allowClient(ctx, row.ClientID); err != nil {
		return err
	}
	if !d.Approve {
		return s.deny(ctx, row.AppDeviceAuthorization.ID)
	}
	return s.approve(ctx, p, row, d)
}

// deny ends a pending flow.
func (s *Service) deny(ctx context.Context, id uuid.UUID) error {
	n, err := s.store.DenyDeviceAuthorization(ctx, id)
	if err != nil {
		return fmt.Errorf("connectedapp: deny: %w", err)
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}

// approve installs the app in the chosen workspace with the granted scopes.
func (s *Service) approve(ctx context.Context, p identity.Principal, row db.GetDeviceAuthorizationByUserCodeRow, d Decide) error {
	workspace, role, err := s.membership(ctx, p.UserID, d.TenantSlug)
	if err != nil {
		return err
	}
	if !identity.Covers(identity.Scopes(role), []string{scopeManage}) {
		return ErrForbidden
	}
	granted, err := grantable(row.AppDeviceAuthorization.RequestedScopes, identity.Scopes(role), d.Scopes)
	if err != nil {
		return err
	}
	return s.install(ctx, row, workspace.ID, granted, p)
}

// membership resolves the workspace and the member's role, refusing both with
// the same not-found a non-member sees.
func (s *Service) membership(ctx context.Context, userID uuid.UUID, slug string) (db.Tenant, identity.Role, error) {
	workspace, err := s.store.GetTenantBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Tenant{}, "", ErrNotFound
	}
	if err != nil {
		return db.Tenant{}, "", fmt.Errorf("connectedapp: read workspace: %w", err)
	}
	role, err := s.store.GetMemberRole(ctx, db.GetMemberRoleParams{TenantID: workspace.ID, UserID: userID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Tenant{}, "", ErrNotFound
	}
	if err != nil {
		return db.Tenant{}, "", fmt.Errorf("connectedapp: read membership: %w", err)
	}
	return workspace, identity.Role(role), nil
}

// install records the installation and marks the flow approved in one
// transaction, so a flow is never approved without the installation it names.
func (s *Service) install(ctx context.Context, row db.GetDeviceAuthorizationByUserCodeRow, tenantID uuid.UUID, granted []string, p identity.Principal) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		installation, err := q.CreateInstallation(ctx, db.CreateInstallationParams{
			AppClientID:        row.AppDeviceAuthorization.AppClientID,
			TenantID:           tenantID,
			GrantedScopes:      granted,
			ApprovedBy:         p.UserID,
			ApprovedIdentityID: pgtypeUUID(p.IdentityID),
		})
		if api.IsUniqueViolation(err) {
			return ErrAlreadyInstalled
		}
		if err != nil {
			return fmt.Errorf("connectedapp: install: %w", err)
		}
		actorID, actorKind := identity.AuditActor(p)
		if err := identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &tenantID, ActorID: actorID, ActorKind: actorKind,
			Action: "app.install", ResourceType: "app_installation", ResourceID: installation.ID.String(), Status: "success",
			Details: map[string]any{"client_id": row.AppDeviceAuthorization.AppClientID.String(), "scopes": granted},
		}); err != nil {
			return err
		}
		return markApproved(ctx, q, approval{
			flowID: row.AppDeviceAuthorization.ID, tenantID: tenantID, granted: granted,
			principal: p, installationID: installation.ID,
		})
	})
}

// approval is what marks a flow approved.
type approval struct {
	flowID         uuid.UUID
	tenantID       uuid.UUID
	granted        []string
	principal      identity.Principal
	installationID uuid.UUID
}

// markApproved moves the pending flow to approved, naming its installation.
func markApproved(ctx context.Context, q db.Querier, a approval) error {
	_, err := q.ApproveDeviceAuthorization(ctx, db.ApproveDeviceAuthorizationParams{
		ID:                 a.flowID,
		TenantID:           pgtypeUUID(a.tenantID),
		GrantedScopes:      a.granted,
		ApprovedBy:         pgtypeUUID(a.principal.UserID),
		ApprovedIdentityID: pgtypeUUID(a.principal.IdentityID),
		InstallationID:     pgtypeUUID(a.installationID),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("connectedapp: approve: %w", err)
	}
	return nil
}

// Installations lists the workspace's installations, revoked ones included, newest first.
func (s *Service) Installations(ctx context.Context, t tenant.Tenant) ([]Installation, error) {
	rows, err := s.store.ListInstallationsByTenant(ctx, t.ID)
	if err != nil {
		return nil, fmt.Errorf("connectedapp: list installations: %w", err)
	}
	out := make([]Installation, len(rows))
	for i, row := range rows {
		out[i] = Installation{
			ID:         row.AppInstallation.ID,
			AppName:    row.DisplayName,
			ClientID:   row.ClientID,
			Scopes:     row.AppInstallation.GrantedScopes,
			Status:     row.AppInstallation.Status,
			ApprovedAt: row.AppInstallation.ApprovedAt,
			RevokedAt:  timePtr(row.AppInstallation.RevokedAt),
			LastUsedAt: timePtr(row.AppInstallation.LastUsedAt),
		}
	}
	return out, nil
}

// RevokeInstallation ends the app's access to the workspace and revokes every
// token it holds.
func (s *Service) RevokeInstallation(ctx context.Context, t tenant.Tenant, actor identity.Principal, id uuid.UUID) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		n, err := q.RevokeInstallation(ctx, db.RevokeInstallationParams{ID: id, TenantID: t.ID})
		if err != nil {
			return fmt.Errorf("connectedapp: revoke installation: %w", err)
		}
		if n == 0 {
			return notRevoked(ctx, q, t, id)
		}
		if err := q.RevokeInstallationTokens(ctx, id); err != nil {
			return fmt.Errorf("connectedapp: revoke installation tokens: %w", err)
		}
		actorID, actorKind := identity.AuditActor(actor)
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &t.ID, ActorID: actorID, ActorKind: actorKind,
			Action: "app.revoke", ResourceType: "app_installation", ResourceID: id.String(), Status: "success",
		})
	})
}

// notRevoked explains a revocation that changed no row: the workspace has no
// such installation, or it was revoked already.
func notRevoked(ctx context.Context, q db.Querier, t tenant.Tenant, id uuid.UUID) error {
	row, err := q.GetInstallation(ctx, db.GetInstallationParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return fmt.Errorf("connectedapp: look up installation: %w", err)
	}
	if row.AppInstallation.Status == "revoked" {
		return ErrAlreadyRevoked
	}
	return ErrNotFound
}

// RegisterClient records an app an operator registered. The client ID is public;
// a connected app has no client secret, because the device flow is defined for
// public clients.
func (s *Service) RegisterClient(ctx context.Context, clientID, displayName, homepageURL string, scopes []string) (db.AppClient, error) {
	displayName = strings.TrimSpace(displayName)
	if displayName == "" {
		return db.AppClient{}, api.Invalid("display_name must not be empty", api.FieldError{Pointer: "/display_name", Code: "required"})
	}
	if len(displayName) > 100 {
		return db.AppClient{}, api.Invalid("display_name must be at most 100 characters", api.FieldError{Pointer: "/display_name", Code: "max_length"})
	}
	clientID = strings.TrimSpace(clientID)
	if clientID == "" {
		clientID = "app_" + uuid.New().String()
	}
	if !clientIDPattern.MatchString(clientID) {
		return db.AppClient{}, api.Invalid("client_id may contain letters, digits, dots, dashes, and underscores",
			api.FieldError{Pointer: "/client_id", Code: "invalid"})
	}
	requested, err := registeredScopes(scopes)
	if err != nil {
		return db.AppClient{}, err
	}
	var app db.AppClient
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		app, err = q.CreateAppClient(ctx, db.CreateAppClientParams{
			ClientID: clientID, DisplayName: displayName, HomepageUrl: strings.TrimSpace(homepageURL), Scopes: requested,
		})
		if api.IsUniqueViolation(err) {
			return api.Invalid("client_id is already registered", api.FieldError{Pointer: "/client_id", Code: "conflict"})
		}
		if err != nil {
			return fmt.Errorf("connectedapp: register client: %w", err)
		}
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			ActorID: "operator", ActorKind: identity.AuditSystem,
			Action: "app.register", ResourceType: "app_client", ResourceID: app.ClientID, Status: "success",
			Details: map[string]any{"display_name": app.DisplayName, "scopes": app.Scopes},
		})
	})
	if err != nil {
		return db.AppClient{}, err
	}
	return app, nil
}

// Clients lists the registered apps, newest first.
func (s *Service) Clients(ctx context.Context) ([]db.AppClient, error) {
	apps, err := s.store.ListAppClients(ctx)
	if err != nil {
		return nil, fmt.Errorf("connectedapp: list clients: %w", err)
	}
	return apps, nil
}

// SuspendClient stops a registered app from starting a flow or using a token.
func (s *Service) SuspendClient(ctx context.Context, clientID string) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		n, err := q.SuspendAppClient(ctx, clientID)
		if err != nil {
			return fmt.Errorf("connectedapp: suspend client: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			ActorID: "operator", ActorKind: identity.AuditSystem,
			Action: "app.suspend", ResourceType: "app_client", ResourceID: clientID, Status: "success",
		})
	})
}

// deviceByUserCode resolves a user code the member typed. User codes are
// case-insensitive and the dashes are optional, so they are canonicalized
// before hashing.
func (s *Service) deviceByUserCode(ctx context.Context, code string) (db.GetDeviceAuthorizationByUserCodeRow, error) {
	row, err := s.store.GetDeviceAuthorizationByUserCode(ctx, identity.HashToken(canonicalUserCode(code)))
	if errors.Is(err, pgx.ErrNoRows) {
		return db.GetDeviceAuthorizationByUserCodeRow{}, ErrNotFound
	}
	if err != nil {
		return db.GetDeviceAuthorizationByUserCodeRow{}, fmt.Errorf("connectedapp: read verification: %w", err)
	}
	if row.AppDeviceAuthorization.Status != "pending" || !s.now().Before(row.AppDeviceAuthorization.ExpiresAt) {
		return db.GetDeviceAuthorizationByUserCodeRow{}, ErrNotFound
	}
	return row, nil
}

// canonicalUserCode uppercases a typed code and removes its dashes and spaces,
// so "bcdf-ghjk" and "BCDFGHJK" name the same authorization.
func canonicalUserCode(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	code = strings.ReplaceAll(code, "-", "")
	return strings.ReplaceAll(code, " ", "")
}

// registeredScopes validates and canonicalizes the scopes an operator registers
// for an app.
func registeredScopes(scopes []string) ([]string, error) {
	normalized := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scope = strings.TrimSpace(scope)
		if scope == "" {
			continue
		}
		if !identity.AppScopeAllowed(scope) {
			return nil, api.Invalid("unknown scope "+scope, api.FieldError{Pointer: "/scopes", Code: "invalid", Detail: "unknown scope " + scope})
		}
		if slices.Contains(normalized, scope) {
			continue
		}
		normalized = append(normalized, scope)
	}
	if len(normalized) == 0 {
		return nil, api.Invalid("at least one scope is required", api.FieldError{Pointer: "/scopes", Code: "required"})
	}
	slices.Sort(normalized)
	return normalized, nil
}

// grantable checks a member's consent: a non-empty subset of what the app
// requested and of what the member currently holds. offline_access is a
// request for a refresh token, not an API permission, so the member's role
// scopes do not have to contain it.
func grantable(requested, approverScopes, granted []string) ([]string, error) {
	if len(granted) == 0 {
		return nil, ErrScopeNotAllowed
	}
	out := make([]string, 0, len(granted))
	for _, scope := range granted {
		if !slices.Contains(requested, scope) {
			return nil, ErrScopeNotAllowed
		}
		if !identity.AppScopeAllowed(scope) && !identity.IsOfflineAccess(scope) {
			return nil, ErrScopeNotAllowed
		}
		if !identity.IsOfflineAccess(scope) && !slices.Contains(approverScopes, scope) {
			return nil, ErrScopeNotAllowed
		}
		if !slices.Contains(out, scope) {
			out = append(out, scope)
		}
	}
	slices.Sort(out)
	return out, nil
}

// describeScopes pairs each requested scope with the consent wording, keeping
// the request's order.
func describeScopes(requested []string) []identity.AppScope {
	descriptions := make(map[string]string)
	for _, entry := range identity.AppScopes() {
		descriptions[entry.Scope] = entry.Description
	}
	descriptions["offline_access"] = "Stay signed in after the access token expires"
	out := make([]identity.AppScope, 0, len(requested))
	for _, scope := range requested {
		description, ok := descriptions[scope]
		if !ok {
			continue
		}
		out = append(out, identity.AppScope{Scope: scope, Description: description})
	}
	return out
}

func timePtr(value pgtype.Timestamptz) *time.Time {
	if !value.Valid {
		return nil
	}
	t := value.Time.UTC()
	return &t
}
