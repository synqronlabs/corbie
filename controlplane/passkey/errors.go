// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package passkey

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// errInternal marks a failure in Corbie's own lookup, so the handler answers 500 rather than
// reporting it as a rejected passkey.
var errInternal = errors.New("passkey: internal failure")

// The passkey resource's domain errors.
var (
	// ErrNotConfigured is a deployment that offers no passkeys.
	ErrNotConfigured = errors.New("passkey: passkeys are not configured")
	// ErrCeremony is a ceremony that is unknown, expired, used, or belongs to another user.
	ErrCeremony = errors.New("passkey: ceremony unknown or expired")
	// ErrInvalidRegistration is a registration response the relying party could not verify.
	ErrInvalidRegistration = errors.New("passkey: the registration response is invalid")
	// ErrAuthentication is a sign-in response the relying party could not verify.
	ErrAuthentication = errors.New("passkey: the passkey could not be verified")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrNotConfigured, Status: http.StatusServiceUnavailable, Code: "passkeys_not_configured", Detail: "this installation does not offer passkeys"},
	{Err: ErrCeremony, Status: http.StatusBadRequest, Code: "invalid_passkey_ceremony", Detail: "the passkey ceremony is unknown, expired, or already used"},
	{Err: ErrInvalidRegistration, Status: http.StatusBadRequest, Code: "invalid_passkey_registration", Detail: "the passkey registration could not be verified"},
	{Err: ErrAuthentication, Status: http.StatusUnauthorized, Code: "passkey_authentication_failed", Detail: "the passkey could not be verified"},
}
