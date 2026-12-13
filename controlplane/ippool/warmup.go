// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

// Warmup belongs to the pool (core/docs/design/delivery.md, "Warmup and throttling"): each of the
// pool's addresses sends at most a step's daily cap a day from the step's day of its warmup, counted
// from the address's warmup start. A pool without steps sends without a cap.

// The bounds the contract states for a pool's steps.
const (
	maxWarmupSteps    = 100
	maxWarmupDay      = 365
	maxWarmupDailyCap = 1_000_000_000
)

// WarmupStep caps each of a pool's addresses at DailyCap messages a day from day Day of its warmup,
// counting the start day as 1, until the next step. ip_pools.warmup_steps stores a JSON array of them.
type WarmupStep struct {
	Day      int32 `json:"day"`
	DailyCap int64 `json:"daily_cap"`
}

// validateWarmupSteps checks a ramp: day 1 first, days increasing, caps positive and never falling.
// A relay pool has none, because smarthosts judge the relay's credentials and not the sending IP.
func validateWarmupSteps(streamType string, steps []WarmupStep) error {
	if len(steps) == 0 {
		return nil
	}
	if streamType == streamTypeRelay {
		return invalidField("warmup_steps", "a relay pool has no warmup steps")
	}
	if len(steps) > maxWarmupSteps {
		return invalidField("warmup_steps", fmt.Sprintf("warmup_steps has at most %d steps", maxWarmupSteps))
	}
	if steps[0].Day != 1 {
		return invalidField("warmup_steps", "the first warmup step is day 1")
	}
	for i, step := range steps {
		switch {
		case step.Day < 1 || step.Day > maxWarmupDay:
			return invalidField("warmup_steps", fmt.Sprintf("a warmup step's day is between 1 and %d", maxWarmupDay))
		case step.DailyCap < 1 || step.DailyCap > maxWarmupDailyCap:
			return invalidField("warmup_steps", fmt.Sprintf("a warmup step's daily_cap is between 1 and %d", maxWarmupDailyCap))
		case i > 0 && step.Day <= steps[i-1].Day:
			return invalidField("warmup_steps", "warmup step days increase")
		case i > 0 && step.DailyCap < steps[i-1].DailyCap:
			return invalidField("warmup_steps", "warmup step caps never fall")
		}
	}
	return nil
}

// encodeWarmupSteps is the stored form of a pool's steps: nil, which stores NULL, for none.
func encodeWarmupSteps(steps []WarmupStep) ([]byte, error) {
	if len(steps) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(steps)
	if err != nil {
		return nil, fmt.Errorf("ippool: encode warmup steps: %w", err)
	}
	return raw, nil
}

// decodeWarmupSteps reads a pool's stored steps; NULL is none.
func decodeWarmupSteps(raw []byte) ([]WarmupStep, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var steps []WarmupStep
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, fmt.Errorf("ippool: decode warmup steps: %w", err)
	}
	return steps, nil
}

// warmupDailyCap is an address's cap on the day of now, as the edge agent computes it
// (service/edge/warmup.go): the cap of the last step whose day it has reached, or the first step's
// before then. Past the last step the last cap holds, and an address with no warmup start counts as
// past it. It is false when the pool has no steps, so the address sends without a cap.
func warmupDailyCap(steps []WarmupStep, startedAt pgtype.Timestamptz, now time.Time) (int64, bool) {
	if len(steps) == 0 {
		return 0, false
	}
	if !startedAt.Valid {
		return steps[len(steps)-1].DailyCap, true
	}
	day := int64(1)
	if now.After(startedAt.Time) {
		day = int64(now.Sub(startedAt.Time)/(24*time.Hour)) + 1
	}
	limit := steps[0].DailyCap
	for _, step := range steps {
		if int64(step.Day) <= day {
			limit = step.DailyCap
		}
	}
	return limit, true
}

// agentWarmup is a pool's steps as an agent's configuration carries them, or nil for none.
func agentWarmup(poolName string, steps []WarmupStep) *events.WarmupSchedule {
	if len(steps) == 0 {
		return nil
	}
	out := &events.WarmupSchedule{Name: poolName, Steps: make([]*events.WarmupStep, len(steps))}
	for i, step := range steps {
		out.Steps[i] = &events.WarmupStep{Day: uint32(step.Day), DailyCap: uint64(step.DailyCap)} // #nosec G115 -- validated positive
	}
	return out
}
