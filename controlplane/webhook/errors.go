// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The webhook endpoint resource's domain errors.
var (
	// ErrNotFound is a webhook endpoint the workspace does not have.
	ErrNotFound = errors.New("webhook: not found")
	// ErrAlreadyExists is a webhook_ref this workspace already uses.
	ErrAlreadyExists = errors.New("webhook: webhook_ref already exists")
	// ErrReferenced is a deactivation or deletion of an endpoint that a published routing script
	// names or a listener delivers its notifications to.
	ErrReferenced = errors.New("webhook: referenced by a published routing script or a listener's notifications")
	// ErrQuotaExceeded is a workspace that has reached its webhook endpoint limit.
	ErrQuotaExceeded = errors.New("webhook: the workspace webhook endpoint quota has been reached")
	// ErrInvalidCredential is a credential header or value that may not be sent to an endpoint.
	ErrInvalidCredential = errors.New("webhook: the credential header or value is invalid")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "webhook_endpoint_not_found", Detail: "webhook endpoint not found"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "webhook_endpoint_already_exists", Detail: "webhook_ref already exists for this workspace"},
	{Err: ErrReferenced, Status: http.StatusConflict, Code: "webhook_endpoint_referenced", Detail: "referenced webhook endpoints cannot be deactivated or deleted"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "webhook_endpoint_quota_exceeded", Detail: "the workspace webhook endpoint quota has been reached"},
	{
		Err: ErrInvalidCredential, Status: http.StatusUnprocessableEntity, Code: "webhook_credential_invalid",
		Detail: "the credential header must be Authorization or an X- header outside the X-Corbie- prefix, and the value must be 1 to 4096 bytes without line breaks",
	},
}
