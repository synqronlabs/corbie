// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
)

func TestWarmupDailyCapFollowsThePoolsSteps(t *testing.T) {
	start := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	started := pgtype.Timestamptz{Time: start, Valid: true}
	steps := []WarmupStep{{Day: 1, DailyCap: 50}, {Day: 3, DailyCap: 500}, {Day: 10, DailyCap: 5000}}
	cases := map[string]struct {
		steps []WarmupStep
		start pgtype.Timestamptz
		now   time.Time
		want  int64
		ok    bool
	}{
		"no steps sends without a cap": {nil, started, start, 0, false},
		"no start is past the ramp":    {steps, pgtype.Timestamptz{}, start, 5000, true},
		"a start ahead is day 1":       {steps, started, start.Add(-time.Hour), 50, true},
		"day 1":                        {steps, started, start.Add(23 * time.Hour), 50, true},
		"day 2 holds day 1's cap":      {steps, started, start.Add(24 * time.Hour), 50, true},
		"day 3":                        {steps, started, start.Add(48 * time.Hour), 500, true},
		"past the last step":           {steps, started, start.Add(100 * 24 * time.Hour), 5000, true},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			got, ok := warmupDailyCap(c.steps, c.start, c.now)
			assert.Equal(t, c.ok, ok)
			assert.Equal(t, c.want, got)
		})
	}
}
