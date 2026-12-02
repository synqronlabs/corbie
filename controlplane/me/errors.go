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
	// ErrLastSignInMethod is a removal that would leave the account with no way to sign in.
	ErrLastSignInMethod = errors.New("me: the account must keep a sign-in method")
	// ErrAccountNotEmpty is a deletion refused because the account still belongs to a workspace or
	// approved a connected-app installation.
	ErrAccountNotEmpty = errors.New("me: the account is not empty")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrSignInMethodNotFound, Status: http.StatusNotFound, Code: "sign_in_method_not_found", Detail: "sign-in method not found"},
	{Err: ErrLastSignInMethod, Status: http.StatusConflict, Code: "last_sign_in_method", Detail: "the account must keep at least one sign-in method"},
	{Err: ErrAccountNotEmpty, Status: http.StatusConflict, Code: "account_not_empty", Detail: "the account still belongs to a workspace or approved a connected app"},
}
