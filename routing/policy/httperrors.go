// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

// Stable corbie.http r.error strings. Scripts may branch on these values, so
// they are part of the documented routing-script API and change only with the
// documentation.
const (
	HTTPErrorTimeout             = "timeout"
	HTTPErrorTransport           = "transport error"
	HTTPErrorEndpointUnavailable = "endpoint is unavailable"
	HTTPErrorCircuitOpen         = "circuit open"
	HTTPErrorConcurrencyLimit    = "endpoint concurrency limit reached"
	HTTPErrorBudgetExhausted     = "invocation budget exhausted"
	HTTPErrorUnavailable         = "http is unavailable"
	HTTPErrorEndpointURLInvalid  = "endpoint URL is invalid"
	HTTPErrorRequestBuild        = "request could not be built"
	HTTPErrorAuthInvalid         = "endpoint credential is invalid"
	HTTPErrorSigningFailed       = "request could not be signed"
	HTTPErrorResponseBodyRead    = "response body could not be read"
)
