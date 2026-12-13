// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package credential

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The credential resource's domain errors.
var (
	// ErrListenerNotFound is a listener the workspace does not have.
	ErrListenerNotFound = errors.New("credential: listener not found")
	// ErrNotFound is a listener credential the workspace does not have.
	ErrNotFound = errors.New("credential: not found")
	// ErrListenerType is a listener that cannot carry a credential.
	ErrListenerType = errors.New("credential: listener credentials require a submission or MTA listener")
	// ErrQuotaExceeded is a workspace or listener that has reached its credential limit.
	ErrQuotaExceeded = errors.New("credential: listener credential quota exceeded")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's, renamed with
// the resource.
var Errors = []api.Mapping{
	{Err: ErrListenerNotFound, Status: http.StatusNotFound, Code: "listener_not_found", Detail: "listener not found"},
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "listener_credential_not_found", Detail: "listener credential not found"},
	{Err: ErrListenerType, Status: http.StatusUnprocessableEntity, Code: "listener_type_invalid", Detail: ErrListenerType.Error()},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "listener_credential_quota_exceeded", Detail: "the listener credential quota has been reached"},
}
