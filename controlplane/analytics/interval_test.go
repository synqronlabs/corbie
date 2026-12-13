// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package analytics

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateInterval(t *testing.T) {
	hourStart := time.Date(2026, 9, 1, 1, 0, 0, 0, time.UTC)
	dayStart := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

	tests := []struct {
		name        string
		start       time.Time
		end         time.Time
		want        Granularity
		wantStep    time.Duration
		wantErrText string
	}{
		{name: "hourly", start: hourStart, end: hourStart.Add(72 * time.Hour), want: GranularityHour, wantStep: time.Hour},
		{name: "daily", start: dayStart, end: dayStart.Add(4 * 24 * time.Hour), want: GranularityDay, wantStep: 24 * time.Hour},
		{name: "reversed", start: hourStart, end: hourStart, wantErrText: "before"},
		{name: "too long", start: dayStart, end: dayStart.Add(32 * 24 * time.Hour), wantErrText: "31 days"},
		{name: "unaligned hour", start: hourStart.Add(time.Minute), end: hourStart.Add(time.Hour), wantErrText: "hour boundaries"},
		{name: "unaligned day", start: dayStart.Add(time.Hour), end: dayStart.Add(4 * 24 * time.Hour), wantErrText: "day boundaries"},
		{name: "non UTC", start: hourStart.In(time.FixedZone("plus-one", 3600)), end: hourStart.Add(time.Hour).In(time.FixedZone("plus-one", 3600)), wantErrText: "use UTC"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			interval, err := validateInterval(tt.start, tt.end)
			if tt.wantErrText != "" {
				require.ErrorContains(t, err, tt.wantErrText)
				require.ErrorIs(t, err, ErrInvalidInterval)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, interval.Granularity)
			assert.Equal(t, tt.wantStep, interval.Step)
			assert.Equal(t, tt.start.UTC(), interval.Start)
		})
	}
}

func TestIntervalErrorsMapToTheContractProblem(t *testing.T) {
	_, err := validateInterval(time.Now(), time.Now().Add(time.Hour))
	require.Error(t, err)
	require.ErrorIs(t, err, ErrInvalidInterval)
}

func TestCompleteBucketsZeroFillsAndTotals(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	interval := Interval{Window: Window{Start: start, End: start.Add(2 * time.Hour)}, Granularity: GranularityHour, Step: time.Hour}
	raw := []TimeBucket{{
		Start:   start.Add(time.Hour),
		Metrics: Metrics{EgressTasks: 3, DataBytes: 1200, Succeeded: 2, Failed: 1, UsageUnits: 4},
	}}

	buckets, summary, err := completeBuckets(raw, interval)
	require.NoError(t, err)
	require.Len(t, buckets, 2)
	assert.EqualValues(t, 0, buckets[0].Metrics.EgressTasks)
	assert.Equal(t, start.Add(time.Hour), buckets[0].End)
	assert.EqualValues(t, 3, buckets[1].Metrics.EgressTasks)
	assert.EqualValues(t, 3, summary.EgressTasks)
	assert.EqualValues(t, 1200, summary.DataBytes)
	assert.EqualValues(t, 4, summary.UsageUnits)
}

func TestCompleteBucketsRejectsUntrustworthyRows(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	interval := Interval{Window: Window{Start: start, End: start.Add(time.Hour)}, Granularity: GranularityHour, Step: time.Hour}

	_, _, err := completeBuckets([]TimeBucket{{Start: start}, {Start: start}}, interval)
	require.ErrorContains(t, err, "duplicate")
	require.ErrorIs(t, err, ErrRepresentation)

	_, _, err = completeBuckets([]TimeBucket{{Start: start.Add(-time.Hour)}}, interval)
	require.ErrorContains(t, err, "out-of-range")

	_, _, err = completeBuckets([]TimeBucket{{Start: start.Add(90 * time.Minute)}}, interval)
	require.ErrorContains(t, err, "out-of-range")
}

func TestAddCountsRefusesOverflow(t *testing.T) {
	_, err := addCounts(math.MaxInt64, 1)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrRepresentation)

	_, err = addCounts(-1)
	require.Error(t, err)

	total, err := addCounts(2, 3)
	require.NoError(t, err)
	assert.EqualValues(t, 5, total)
}

func TestValidateLifecycleRange(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)

	require.NoError(t, validateLifecycleRange(start, start.Add(7*24*time.Hour), start.Add(8*24*time.Hour)))

	err := validateLifecycleRange(start, start.Add(8*24*time.Hour), start.Add(8*24*time.Hour))
	require.ErrorContains(t, err, "may not exceed 7 days")
	require.ErrorIs(t, err, ErrInvalidInterval)

	err = validateLifecycleRange(start, start.Add(24*time.Hour), start.Add(9*24*time.Hour))
	require.ErrorContains(t, err, "may not exceed 8 days")

	err = validateLifecycleRange(start, start.Add(24*time.Hour), start.Add(23*time.Hour))
	require.ErrorContains(t, err, "precede")
}

func TestValidateObservationEndRequiresUTC(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	interval := Interval{Window: Window{Start: start, End: start.Add(time.Hour)}, Granularity: GranularityHour, Step: time.Hour}

	_, err := validateObservationEnd(start.Add(2*time.Hour).In(time.FixedZone("plus-one", 3600)), interval)
	require.ErrorContains(t, err, "observation_end_at must use UTC")

	end, err := validateObservationEnd(start.Add(2*time.Hour), interval)
	require.NoError(t, err)
	assert.Equal(t, time.UTC, end.Location())
}

func TestCompleteHeatmapFillsEveryCellInOrder(t *testing.T) {
	cells, err := completeHeatmap([]HeatmapCell{{ISOWeekday: 2, Hour: 3, Tasks: 7}})
	require.NoError(t, err)
	require.Len(t, cells, 168)
	assert.Equal(t, 1, cells[0].ISOWeekday)
	assert.Equal(t, 0, cells[0].Hour)
	assert.EqualValues(t, 0, cells[0].Tasks)
	// Monday's cells come first, then Tuesday's.
	assert.Equal(t, 2, cells[24].ISOWeekday)
	assert.Equal(t, 3, cells[27].Hour)
	assert.EqualValues(t, 7, cells[27].Tasks)
	assert.Equal(t, 7, cells[167].ISOWeekday)
	assert.Equal(t, 23, cells[167].Hour)

	_, err = completeHeatmap([]HeatmapCell{{ISOWeekday: 0, Hour: 3}})
	require.Error(t, err)
	require.ErrorIs(t, err, ErrRepresentation)

	_, err = completeHeatmap([]HeatmapCell{{ISOWeekday: 2, Hour: 24}})
	require.Error(t, err)
}

func TestCompleteTaskSizesZeroFillsAndRejectsInvalidStatistics(t *testing.T) {
	start := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
	interval := Interval{Window: Window{Start: start, End: start.Add(2 * time.Hour)}, Granularity: GranularityHour, Step: time.Hour}

	buckets, err := completeTaskSizes([]TaskSizeBucket{{Start: start.Add(time.Hour), SampleCount: 2, Average: 100, P50: 90}}, interval)
	require.NoError(t, err)
	require.Len(t, buckets, 2)
	assert.EqualValues(t, 0, buckets[0].SampleCount)
	assert.EqualValues(t, 2, buckets[1].SampleCount)

	_, err = completeTaskSizes([]TaskSizeBucket{{Start: start, SampleCount: 1, Average: math.NaN()}}, interval)
	require.ErrorContains(t, err, "percentile")
	require.ErrorIs(t, err, ErrRepresentation)

	_, err = completeTaskSizes([]TaskSizeBucket{{Start: start, SampleCount: -1}}, interval)
	require.Error(t, err)

	_, err = completeTaskSizes([]TaskSizeBucket{{Start: start}, {Start: start}}, interval)
	require.ErrorContains(t, err, "duplicate")
}

func TestNormalizeRecipientDomain(t *testing.T) {
	domain, err := normalizeRecipientDomain(" Example.COM. ")
	require.NoError(t, err)
	assert.Equal(t, "example.com", domain)

	for _, value := range []string{"", "localhost", "*.example.com", "no-dot", "192.0.2.1", "-bad.example.com", "bad_.example.com"} {
		_, err := normalizeRecipientDomain(value)
		assert.ErrorIs(t, err, ErrInvalidRecipientDomain, value)
	}
}
