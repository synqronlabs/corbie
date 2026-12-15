// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package identity

import "slices"

// Role is a member's role in a workspace.
type Role string

// The roles, as stored in workspace_members.
const (
	RoleOwner    Role = "owner"
	RoleAdmin    Role = "admin"
	RoleOperator Role = "operator"
)

// PlatformAdminScope is the scope every platform-only operation requires.
const PlatformAdminScope = "platform.admin"

// configureScopes is what configuring a workspace's mail takes: mxRaven's operator bundle, without
// identity_providers (mxRaven's per-workspace identity providers, dropped), plus reading the
// workspace's connected apps.
var configureScopes = []string{
	"tenant.read",
	"domains.read", "domains.write", "domains.delete",
	"listeners.read", "listeners.write", "listeners.delete",
	"rules.read", "rules.write", "rules.publish",
	"auto_reply_templates.read", "auto_reply_templates.write", "auto_reply_templates.delete",
	"smtp_forward_destinations.read", "smtp_forward_destinations.write", "smtp_forward_destinations.delete",
	"smtp_relays.read", "smtp_relays.write", "smtp_relays.delete",
	"storage_integrations.read", "storage_integrations.write", "storage_integrations.delete",
	"webhook_endpoints.read", "webhook_endpoints.write", "webhook_endpoints.delete",
	"webhook_subscriptions.read", "webhook_subscriptions.write", "webhook_subscriptions.delete",
	"listener_credentials.read", "listener_credentials.write", "listener_credentials.delete",
	"connected_apps.read",
}

// manageScopes is what managing a workspace adds: the rest of mxRaven's owner bundle, members, and
// API tokens. What only an owner may do among them (changing or removing an owner) is checked by
// role, not by scope.
var manageScopes = []string{
	"tenant.write", "credentials.write", "audit.read",
	"members.write", "api_tokens.read", "api_tokens.write", "api_tokens.delete",
	"connected_apps.write",
}

// Scopes returns the scopes a role grants in its workspace, sorted; an unknown role grants none.
func Scopes(role Role) []string {
	var scopes []string
	switch role {
	case RoleOwner, RoleAdmin:
		scopes = slices.Concat(configureScopes, []string{"members.read"}, manageScopes)
	case RoleOperator:
		scopes = slices.Concat(configureScopes, []string{"members.read"})
	default:
		return nil
	}
	slices.Sort(scopes)
	return scopes
}

// Valid reports whether r is a role.
func (r Role) Valid() bool {
	return r == RoleOwner || r == RoleAdmin || r == RoleOperator
}

// Covers reports whether granted includes every scope in required.
func Covers(granted, required []string) bool {
	for _, scope := range required {
		if !slices.Contains(granted, scope) {
			return false
		}
	}
	return true
}
