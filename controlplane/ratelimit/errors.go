// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The rate-limit resource's domain errors.
var (
	// ErrListenerNotFound is a listener the workspace does not have.
	ErrListenerNotFound = errors.New("ratelimit: listener not found for this tenant")
	// ErrListenerNotMTA is a rate-limit override on a listener that is not for inbound mail.
	ErrListenerNotMTA = errors.New("ratelimit: listener is not an MTA listener")
	// ErrMessageRateTooHigh is an override whose message rate exceeds what it inherits.
	ErrMessageRateTooHigh = errors.New("ratelimit: message_rate_per_minute must be less than or equal to the inherited limit")
	// ErrRecipientRateTooHigh is an override whose recipient rate exceeds what it inherits.
	ErrRecipientRateTooHigh = errors.New("ratelimit: recipient_rate_per_minute must be less than or equal to the inherited limit")
	// ErrTaskRateTooHigh is an override whose task rate exceeds what it inherits.
	ErrTaskRateTooHigh = errors.New("ratelimit: task_rate_per_minute must be less than or equal to the inherited limit")
	// ErrBurstTooHigh is an override whose burst exceeds what it inherits.
	ErrBurstTooHigh = errors.New("ratelimit: burst must be less than or equal to the inherited limit")
	// ErrMaxConcurrencyTooHigh is an override whose concurrency exceeds what it inherits.
	ErrMaxConcurrencyTooHigh = errors.New("ratelimit: max_concurrency must be less than or equal to the inherited limit")
	// ErrOperationNotFound is a control-plane operation with no default rate limit.
	ErrOperationNotFound = errors.New("ratelimit: operation rate limit not found")
	// ErrOperationNotRateLimitable is an operation that cannot carry a rate limit because it is
	// not tenant-bound.
	ErrOperationNotRateLimitable = errors.New("ratelimit: operation_id must identify a tenant-bound operation")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrListenerNotFound, Status: http.StatusNotFound, Code: "listener_not_found", Detail: "listener not found for this tenant"},
	{Err: ErrListenerNotMTA, Status: http.StatusUnprocessableEntity, Code: "listener_type_invalid", Detail: "listener is not an MTA listener"},
	{Err: ErrMessageRateTooHigh, Status: http.StatusUnprocessableEntity, Code: "mta_rate_limit_not_strict_enough", Detail: ErrMessageRateTooHigh.Error()},
	{Err: ErrRecipientRateTooHigh, Status: http.StatusUnprocessableEntity, Code: "mta_rate_limit_not_strict_enough", Detail: ErrRecipientRateTooHigh.Error()},
	{Err: ErrTaskRateTooHigh, Status: http.StatusUnprocessableEntity, Code: "mta_rate_limit_not_strict_enough", Detail: ErrTaskRateTooHigh.Error()},
	{Err: ErrBurstTooHigh, Status: http.StatusUnprocessableEntity, Code: "mta_rate_limit_not_strict_enough", Detail: ErrBurstTooHigh.Error()},
	{Err: ErrMaxConcurrencyTooHigh, Status: http.StatusUnprocessableEntity, Code: "mta_rate_limit_not_strict_enough", Detail: ErrMaxConcurrencyTooHigh.Error()},
	{Err: ErrOperationNotFound, Status: http.StatusNotFound, Code: "control_plane_rate_limit_not_found", Detail: "operation rate limit not found"},
	{Err: ErrOperationNotRateLimitable, Status: http.StatusUnprocessableEntity, Code: "operation_not_rate_limitable", Detail: "operation_id must identify a tenant-bound operation"},
}
