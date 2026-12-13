// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package connectedapp

import (
	"context"
	"time"

	rootlimit "corbie.sh/ratelimit"
)

// The device flow's per-client cap, in addition to the per-address limits the control plane
// applies to the flow's endpoints. One bucket serves every operation, so an app cannot move
// between them to widen its budget.
const (
	// ClientRequestsPerMinute is the per-client device-flow rate.
	ClientRequestsPerMinute = 120.0
	// ClientBurst is the per-client device-flow burst.
	ClientBurst    = 30
	clientStateTTL = time.Minute
)

// ClientLimiter reserves request budget. *ratelimit.ValkeyLimiter implements it.
type ClientLimiter interface {
	Reserve(ctx context.Context, buckets []rootlimit.Bucket) (rootlimit.Reservation, error)
}

// ClientBucket is the single device-flow budget a client shares across its requests.
func ClientBucket(clientID string) string {
	return "control-plane:connected-app:client:" + clientID
}

// allowClient consumes one request from the client's device-flow budget. A nil limiter leaves the
// flow to the per-address limits.
func (s *Service) allowClient(ctx context.Context, clientID string) error {
	if s.limiter == nil || clientID == "" {
		return nil
	}
	_, err := s.limiter.Reserve(ctx, []rootlimit.Bucket{{
		Key: ClientBucket(clientID), RatePerMinute: ClientRequestsPerMinute, Burst: ClientBurst,
		TokenCost: 1, StateTTL: clientStateTTL,
	}})
	return err
}
