// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package identity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"

	db "corbie.sh/store/postgres/gen"
)

// AppScope is one permission a connected app may request, with the wording the
// consent screen shows. The catalog is the same source the approval validates
// against, so an app can never be granted something it was not registered for.
type AppScope struct {
	Scope       string
	Description string
}

// appScopeDescriptions names every grantable scope. Instance-wide
// administration (platform.admin) is never grantable to an app, and the
// catalog is the union of the role bundles without it.
// #nosec G101 -- scope names and consent wording, not credentials.
var appScopeDescriptions = map[string]string{
	"tenant.read":                      "Read the workspace's settings",
	"tenant.write":                     "Change the workspace's settings",
	"credentials.write":                "Change the workspace's credentials",
	"audit.read":                       "Read the workspace's audit log",
	"members.read":                     "See who belongs to the workspace",
	"members.write":                    "Invite and remove members and change their roles",
	"api_tokens.read":                  "See API tokens",
	"api_tokens.write":                 "Create API tokens",
	"api_tokens.delete":                "Revoke API tokens",
	"domains.read":                     "See the workspace's domains",
	"domains.write":                    "Add and change domains",
	"domains.delete":                   "Remove domains",
	"listeners.read":                   "See the workspace's listeners",
	"listeners.write":                  "Add and change listeners",
	"listeners.delete":                 "Remove listeners",
	"rules.read":                       "See routing scripts",
	"rules.write":                      "Write routing scripts",
	"rules.publish":                    "Publish routing scripts",
	"auto_reply_templates.read":        "See auto-reply templates",
	"auto_reply_templates.write":       "Write auto-reply templates",
	"auto_reply_templates.delete":      "Remove auto-reply templates",
	"smtp_forward_destinations.read":   "See forwarding destinations",
	"smtp_forward_destinations.write":  "Add and change forwarding destinations",
	"smtp_forward_destinations.delete": "Remove forwarding destinations",
	"smtp_relays.read":                 "See smarthost relays",
	"smtp_relays.write":                "Add and change smarthost relays",
	"smtp_relays.delete":               "Remove smarthost relays",
	"storage_integrations.read":        "See storage integrations",
	"storage_integrations.write":       "Add and change storage integrations",
	"storage_integrations.delete":      "Remove storage integrations",
	"webhook_endpoints.read":           "See webhook endpoints",
	"webhook_endpoints.write":          "Add and change webhook endpoints",
	"webhook_endpoints.delete":         "Remove webhook endpoints",
	"webhook_subscriptions.read":       "See which webhook endpoints receive a listener's events",
	"webhook_subscriptions.write":      "Send a listener's events to webhook endpoints",
	"webhook_subscriptions.delete":     "Stop sending a listener's events to webhook endpoints",
	"listener_credentials.read":        "See listener credentials",
	"listener_credentials.write":       "Create listener credentials",
	"listener_credentials.delete":      "Revoke listener credentials",
	"connected_apps.read":              "See connected apps",
	"connected_apps.write":             "Approve and revoke connected apps",
}

// AppScopes returns the grantable scope catalog, sorted by scope.
func AppScopes() []AppScope {
	scopes := make([]AppScope, 0, len(appScopeDescriptions))
	for scope, description := range appScopeDescriptions {
		scopes = append(scopes, AppScope{Scope: scope, Description: description})
	}
	slices.SortFunc(scopes, func(a, b AppScope) int { return strings.Compare(a.Scope, b.Scope) })
	return scopes
}

// AppScopeAllowed reports whether scope may be granted to a connected app. The
// OIDC marker offline_access is allowed in a request but grants no API
// permission, and it is not part of the catalog.
func AppScopeAllowed(scope string) bool {
	_, ok := appScopeDescriptions[scope]
	return ok
}

// IsOfflineAccess reports whether scope asks for a refresh token.
func IsOfflineAccess(scope string) bool {
	return scope == "offline_access"
}

// IntersectScopes returns the scopes in both lists, sorted. An app principal is
// the intersection of the approving member's current scopes and the scopes the
// installation was granted, so neither can widen it alone.
func IntersectScopes(a, b []string) []string {
	seen := make(map[string]struct{}, len(a))
	for _, scope := range a {
		seen[scope] = struct{}{}
	}
	var both []string
	for _, scope := range b {
		if _, ok := seen[scope]; ok {
			both = append(both, scope)
		}
	}
	slices.Sort(both)
	return slices.Compact(both)
}

// AppTokenStore is what an app access token is resolved against.
// *db.Queries implements it.
type AppTokenStore interface {
	GetAppToken(ctx context.Context, id uuid.UUID) (db.GetAppTokenRow, error)
	GetMemberRole(ctx context.Context, arg db.GetMemberRoleParams) (string, error)
	TouchAppToken(ctx context.Context, id uuid.UUID) error
	TouchInstallation(ctx context.Context, id uuid.UUID) error
}

// AppTokens authenticates a connected app's access token. The token is the
// OIDC library's encrypted "<token id>:<installation id>" value; only the row
// by that ID is stored, so revoking the token, its installation, its client, or
// the approving member's membership ends access on the next request.
type AppTokens struct {
	store  AppTokenStore
	crypto Decrypter
	now    func() time.Time
}

// Decrypter opens an app access token. The connected-app provider supplies the
// same AES-256-GCM implementation it encrypts with.
type Decrypter interface {
	Decrypt(string) (string, error)
}

// NewAppTokens returns AppTokens; now defaults to time.Now.
func NewAppTokens(store AppTokenStore, crypto Decrypter, now func() time.Time) (*AppTokens, error) {
	if store == nil || crypto == nil {
		return nil, errors.New("identity: an app token store and decrypter are required")
	}
	if now == nil {
		now = time.Now
	}
	return &AppTokens{store: store, crypto: crypto, now: now}, nil
}

// TokenPrefixAppRefresh marks a connected app's refresh token, so secret
// scanners can recognize one; the access token is the library's encrypted
// format and has no prefix.
const TokenPrefixAppRefresh = "cbr_"

// Authenticate resolves an app access token to its principal.
func (a *AppTokens) Authenticate(ctx context.Context, token string) (Principal, error) {
	tokenID, installationID, err := a.decrypt(token)
	if err != nil {
		return Principal{}, ErrUnauthenticated
	}
	row, err := a.store.GetAppToken(ctx, tokenID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, fmt.Errorf("identity: read app token: %w", err)
	}
	now := a.now()
	switch {
	case row.AppToken.RevokedAt.Valid,
		!now.Before(row.AppToken.ExpiresAt),
		row.AppInstallation.Status != "active",
		row.AppInstallation.ID != installationID,
		row.ClientStatus != "active":
		return Principal{}, ErrUnauthenticated
	}
	role, err := a.store.GetMemberRole(ctx, db.GetMemberRoleParams{
		TenantID: row.AppInstallation.TenantID, UserID: row.AppInstallation.ApprovedBy,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		// The approving member left the workspace; the installation no longer
		// has anyone whose authority it borrows.
		return Principal{}, ErrUnauthenticated
	}
	if err != nil {
		return Principal{}, fmt.Errorf("identity: read app approver: %w", err)
	}
	scopes := IntersectScopes(Scopes(Role(role)), row.AppInstallation.GrantedScopes)
	// Recording use is best effort: a failed touch must not refuse a valid token.
	_ = a.touch(ctx, row)
	return Principal{
		Kind:           App,
		UserID:         row.AppInstallation.ApprovedBy,
		InstallationID: row.AppInstallation.ID,
		TenantID:       row.AppInstallation.TenantID,
		Role:           Role(role),
		Scopes:         scopes,
	}, nil
}

// touch records use at most once a minute, ignoring a store failure.
func (a *AppTokens) touch(ctx context.Context, row db.GetAppTokenRow) error {
	if err := a.store.TouchAppToken(ctx, row.AppToken.ID); err != nil {
		return err
	}
	return a.store.TouchInstallation(ctx, row.AppInstallation.ID)
}

// decrypt returns the token's ID and installation ID.
func (a *AppTokens) decrypt(token string) (uuid.UUID, uuid.UUID, error) {
	plaintext, err := a.crypto.Decrypt(token)
	if err != nil {
		return uuid.Nil(), uuid.Nil(), fmt.Errorf("decrypt app token: %w", err)
	}
	tokenPart, installationPart, ok := strings.Cut(plaintext, ":")
	if !ok {
		return uuid.Nil(), uuid.Nil(), errors.New("app token has no installation")
	}
	tokenID, err := uuid.Parse(tokenPart)
	if err != nil {
		return uuid.Nil(), uuid.Nil(), fmt.Errorf("app token id: %w", err)
	}
	installationID, err := uuid.Parse(installationPart)
	if err != nil {
		return uuid.Nil(), uuid.Nil(), fmt.Errorf("app token installation: %w", err)
	}
	return tokenID, installationID, nil
}
