// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import otelmetric "go.opentelemetry.io/otel/metric"

// Histogram bucket boundaries. The SDK default (0 to 10 000) suits neither seconds nor bytes, so
// every histogram names the family its values fall in. Durations are in seconds (unit "s"), as
// OpenTelemetry's conventions ask; sizes are in bytes ("By").
var (
	// fastDurationBounds covers in-process work and protocol round trips: SMTP commands, routing
	// scripts, verification, HTTP calls.
	fastDurationBounds = []float64{0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60}
	// slowDurationBounds covers work that talks to remote systems end to end: deliveries, uploads,
	// batch inserts, jobs.
	slowDurationBounds = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600}
	// ageBounds covers how long work waited: queue age, retry delays, capacity waits. It reaches
	// three days, past the longest egress task lifetime.
	ageBounds = []float64{0.1, 1, 5, 15, 30, 60, 300, 900, 1800, 3600, 7200, 14400, 43200, 86400, 172800, 259200}
	// sizeBounds covers message and response sizes from 1 KiB to 50 MiB.
	sizeBounds = []float64{1024, 4096, 16384, 65536, 262144, 1048576, 4194304, 10485760, 26214400, 52428800}
	// countBounds covers small counts: recipients, contexts, jobs and messages per batch.
	countBounds = []float64{1, 2, 5, 10, 25, 50, 100, 250, 500, 1000, 5000}
)

// FastDuration buckets a histogram of short durations in seconds.
func FastDuration() otelmetric.HistogramOption {
	return otelmetric.WithExplicitBucketBoundaries(fastDurationBounds...)
}

// SlowDuration buckets a histogram of end-to-end remote work in seconds.
func SlowDuration() otelmetric.HistogramOption {
	return otelmetric.WithExplicitBucketBoundaries(slowDurationBounds...)
}

// Age buckets a histogram of waiting time in seconds, up to three days.
func Age() otelmetric.HistogramOption {
	return otelmetric.WithExplicitBucketBoundaries(ageBounds...)
}

// Size buckets a histogram of byte sizes.
func Size() otelmetric.HistogramOption {
	return otelmetric.WithExplicitBucketBoundaries(sizeBounds...)
}

// Count buckets a histogram of small counts.
func Count() otelmetric.HistogramOption {
	return otelmetric.WithExplicitBucketBoundaries(countBounds...)
}
