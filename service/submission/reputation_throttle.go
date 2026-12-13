// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"fmt"
	"math"
	"time"

	"uuid"

	ravenserver "github.com/synqronlabs/raven/server"

	"corbie.sh/config"
	"corbie.sh/ratelimit"
)

const submissionThrottleHashTag = "{submission-reputation-throttle}"

type tenantSubmissionThrottlePolicy struct {
	BaseRecipientRatePerMinute float64
	Burst                      int
	MaxConcurrency             int
	MinRateMultiplier          float64
	ReputationScore            int32
}

type submissionThrottlePolicyStore interface {
	GetTenantSubmissionThrottlePolicy(context.Context, uuid.UUID) (tenantSubmissionThrottlePolicy, error)
}

type reputationThrottle struct {
	cfg     config.SMTPSubmissionReputationThrottle
	limiter ratelimit.Limiter
	store   submissionThrottlePolicyStore
}

func newReputationThrottleFromConfig(ctx context.Context, cfg config.SMTPSubmissionReputationThrottle, store submissionThrottlePolicyStore) (*reputationThrottle, error) {
	resolved, err := config.ResolveSMTPSubmissionReputationThrottle(cfg)
	if err != nil {
		return nil, err
	}
	if !resolved.Enabled {
		return nil, nil
	}
	if store == nil {
		return nil, fmt.Errorf("smtp submission reputation throttle: policy store is nil")
	}

	var limiter ratelimit.Limiter
	switch resolved.Backend {
	case "memory":
		limiter = ratelimit.NewMemoryLimiter(time.Duration(resolved.ReservationTTLSeconds) * time.Second)
	case "valkey":
		limiter, err = ratelimit.NewValkeyLimiter(ctx, ratelimit.ValkeyOptions{
			Addresses:         resolved.Valkey.Addresses,
			Username:          resolved.Valkey.Username,
			Password:          resolved.Valkey.Password,
			DB:                resolved.Valkey.DB,
			KeyPrefix:         resolved.Valkey.KeyPrefix,
			HashTag:           submissionThrottleHashTag,
			ClientName:        "corbie-smtp-submission-reputation-throttle",
			ConnectTimeout:    time.Duration(resolved.Valkey.ConnectTimeoutSeconds) * time.Second,
			ReservationTTL:    time.Duration(resolved.ReservationTTLSeconds) * time.Second,
			ForceSingleClient: len(resolved.Valkey.Addresses) == 1,
			TLSCAFile:         resolved.Valkey.TLSCAFile,
			TLSServerName:     resolved.Valkey.TLSServerName,
		})
		if err != nil {
			return nil, fmt.Errorf("smtp submission reputation throttle: %w", err)
		}
	default:
		return nil, fmt.Errorf("smtp submission reputation throttle: unsupported backend %q", resolved.Backend)
	}

	return &reputationThrottle{cfg: resolved, limiter: limiter, store: store}, nil
}

// Reserve implements the Reserve control-plane operation for the calling tenant.
func (t *reputationThrottle) Reserve(ctx context.Context, tenantID uuid.UUID, recipientCount int) (ratelimit.Reservation, error) {
	if t == nil || t.limiter == nil {
		return ratelimit.NoopReservation{}, nil
	}
	if tenantID == uuid.Nil() {
		return nil, fmt.Errorf("tenant id is not resolved")
	}
	if recipientCount <= 0 {
		return ratelimit.NoopReservation{}, nil
	}
	policy, err := t.store.GetTenantSubmissionThrottlePolicy(ctx, tenantID)
	if err != nil {
		return nil, fmt.Errorf("load tenant submission throttle policy: %w", err)
	}
	multiplier := reputationRateMultiplier(policy.ReputationScore, policy.MinRateMultiplier)
	effectiveRate := policy.BaseRecipientRatePerMinute * multiplier
	if effectiveRate <= 0 {
		effectiveRate = policy.BaseRecipientRatePerMinute * policy.MinRateMultiplier
	}
	burst := max(max(int(math.Ceil(float64(policy.Burst)*multiplier)), recipientCount), 1)
	return t.limiter.Reserve(ctx, []ratelimit.Bucket{{
		Key:             "submission:tenant:" + tenantID.String() + ":recipient",
		RatePerMinute:   effectiveRate,
		Burst:           burst,
		TokenCost:       recipientCount,
		MaxConcurrency:  policy.MaxConcurrency,
		ConcurrencyCost: 1,
	}})
}

// Ping implements the Ping control-plane operation for the calling tenant.
func (t *reputationThrottle) Ping(ctx context.Context) error {
	if t == nil || t.limiter == nil {
		return nil
	}
	return t.limiter.Ping(ctx)
}

// Close implements the Close control-plane operation for the calling tenant.
func (t *reputationThrottle) Close() {
	if t != nil && t.limiter != nil {
		t.limiter.Close()
	}
}

func reputationRateMultiplier(score int32, minimum float64) float64 {
	if minimum < 0 {
		minimum = 0
	}
	if minimum > 1 {
		minimum = 1
	}
	if score < 0 {
		score = 0
	}
	if score > 100 {
		score = 100
	}
	multiplier := float64(score) / 100.0
	if multiplier < minimum {
		return minimum
	}
	return multiplier
}

func smtpReputationRateLimitError(error) *ravenserver.SMTPError {
	return &ravenserver.SMTPError{
		Code:         451,
		EnhancedCode: ravenserver.EnhancedCode{4, 7, 0},
		Message:      "temporarily rate limited",
	}
}
