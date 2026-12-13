// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"math"
	"strings"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
)

// minimumRequestsPerMinute is the contract's smallest control-plane rate.
const minimumRequestsPerMinute = 0.000001

// validatePolicy checks an MTA policy before it is stored.
func validatePolicy(policy Policy) error {
	switch {
	case policy.MessageRatePerMinute <= 0:
		return api.Invalidf("message_rate_per_minute must be positive")
	case policy.RecipientRatePerMinute <= 0:
		return api.Invalidf("recipient_rate_per_minute must be positive")
	case policy.TaskRatePerMinute <= 0:
		return api.Invalidf("task_rate_per_minute must be positive")
	case policy.Burst <= 0:
		return api.Invalidf("burst must be positive")
	case policy.MaxConcurrency <= 0:
		return api.Invalidf("max_concurrency must be positive")
	default:
		return nil
	}
}

// validateRequestPolicy checks a control-plane policy before it is stored.
func validateRequestPolicy(policy RequestPolicy) error {
	if math.IsNaN(policy.RequestsPerMinute) || math.IsInf(policy.RequestsPerMinute, 0) ||
		policy.RequestsPerMinute < minimumRequestsPerMinute {
		return api.Invalidf("requests_per_minute must be a finite number greater than or equal to 0.000001")
	}
	if policy.Burst <= 0 {
		return api.Invalidf("burst must be greater than zero")
	}
	return nil
}

// validateNotLooser refuses an override that widens any value it inherits.
func validateNotLooser(override, parent Policy) error {
	switch {
	case override.MessageRatePerMinute > parent.MessageRatePerMinute:
		return ErrMessageRateTooHigh
	case override.RecipientRatePerMinute > parent.RecipientRatePerMinute:
		return ErrRecipientRateTooHigh
	case override.TaskRatePerMinute > parent.TaskRatePerMinute:
		return ErrTaskRateTooHigh
	case override.Burst > parent.Burst:
		return ErrBurstTooHigh
	case override.MaxConcurrency > parent.MaxConcurrency:
		return ErrMaxConcurrencyTooHigh
	default:
		return nil
	}
}

// supportsTenantRateLimits reports whether the contract makes an operation tenant-bound, the only
// operations a tenant override may rate-limit. The operation id must be exactly as written: no
// empty value and no surrounding space.
func supportsTenantRateLimits(operationID string) bool {
	if operationID == "" || strings.TrimSpace(operationID) != operationID {
		return false
	}
	policy, ok := gen.OperationPolicies[operationID]
	return ok && policy.TenantBound
}
