// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package connectedapp serves connected apps: operators register an app, a
// signed-in member approves it for one workspace, and the app receives access
// and refresh tokens through the RFC 8628 device flow
// (docs/concepts/identity/connected-applications.md).
//
// The device authorization endpoint and the code generation are the pinned
// OIDC library's (github.com/zitadel/oidc/v3/pkg/op); the token endpoint is
// ours because the library's refresh grant mints an ID token unconditionally,
// and Corbie's apps receive access and refresh tokens only.
package connectedapp

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// Errors the resource answers over the control-plane API.
var (
	// ErrNotFound is an unknown installation, or a verification code that is
	// unknown, expired, already used, or for another workspace.
	ErrNotFound = errors.New("connectedapp: not found")
	// ErrAlreadyInstalled is a second live approval of the same app in the same
	// workspace; the workspace revokes the existing installation first.
	ErrAlreadyInstalled = errors.New("connectedapp: already installed")
	// ErrAlreadyRevoked is a revocation of an installation that was revoked
	// already; it stays listed as history.
	ErrAlreadyRevoked = errors.New("connectedapp: already revoked")
	// ErrScopeNotAllowed is a grant that is empty, outside what the app
	// requested, or outside what the approving member holds.
	ErrScopeNotAllowed = errors.New("connectedapp: scope not allowed")
	// ErrInvalidClient is an unknown or suspended app.
	ErrInvalidClient = errors.New("connectedapp: invalid client")
	// ErrForbidden is a member who may not manage the workspace's connected apps.
	ErrForbidden = errors.New("connectedapp: forbidden")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "connected_app_not_found", Detail: "connected app or verification code not found"},
	{Err: ErrAlreadyInstalled, Status: http.StatusConflict, Code: "connected_app_already_installed", Detail: "the app is already installed in this workspace"},
	{Err: ErrAlreadyRevoked, Status: http.StatusConflict, Code: "connected_app_already_revoked", Detail: "the installation is already revoked"},
	{Err: ErrScopeNotAllowed, Status: http.StatusUnprocessableEntity, Code: "connected_app_scope_invalid", Detail: "the granted scopes must be a non-empty subset of what the app requested and what you may grant"},
	{Err: ErrForbidden, Status: http.StatusForbidden, Code: "connected_apps_forbidden", Detail: "only an owner or administrator manages the workspace's connected apps"},
}

// OAuth errors the token endpoint returns, as RFC 6749 and RFC 8628 name them.
var (
	ErrAuthorizationPending = errors.New("authorization_pending")
	ErrSlowDown             = errors.New("slow_down")
	ErrAccessDenied         = errors.New("access_denied")
	ErrExpiredToken         = errors.New("expired_token")
	ErrInvalidGrant         = errors.New("invalid_grant")
	ErrInvalidScope         = errors.New("invalid_scope")
	ErrUnsupportedGrant     = errors.New("unsupported_grant_type")
)
