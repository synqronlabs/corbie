// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package me

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The signed-in user resource's domain errors.
var (
	// ErrSignInMethodNotFound is a method the caller does not have.
	ErrSignInMethodNotFound = errors.New("me: sign-in method not found")
	// ErrLastIdentityProvider is a removal that would leave the account with no identity provider.
	// A passkey is a sign-in method but not an identity provider.
	ErrLastIdentityProvider = errors.New("me: the account must keep an identity provider")
	// ErrAccountNotEmpty is a deletion refused because the account still belongs to a workspace or
	// approved a connected-app installation.
	ErrAccountNotEmpty = errors.New("me: the account is not empty")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrSignInMethodNotFound, Status: http.StatusNotFound, Code: "sign_in_method_not_found", Detail: "sign-in method not found"},
	{Err: ErrLastIdentityProvider, Status: http.StatusConflict, Code: "last_identity_provider", Detail: "the account must keep at least one identity provider"},
	{Err: ErrAccountNotEmpty, Status: http.StatusConflict, Code: "account_not_empty", Detail: "the account still belongs to a workspace or approved a connected app"},
}
