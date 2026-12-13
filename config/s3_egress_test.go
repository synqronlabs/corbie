// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveS3EgressNormalizesAndDefaults(t *testing.T) {
	cfg := validS3EgressConfig()
	cfg.NodeID = "  s3-node  "
	cfg.StreamName = ""
	cfg.Subject = ""

	resolved, err := ResolveS3Egress(cfg)
	require.NoError(t, err)

	assert.Equal(t, "s3-node", resolved.NodeID)
	assert.Equal(t, "/var/lib/corbie/archive", resolved.ScratchDir)
	assert.Equal(t, DefaultS3EgressStreamName, resolved.StreamName)
	assert.Equal(t, DefaultS3EgressSubject, resolved.Subject)
	assert.Equal(t, DefaultS3PerBucketRate, resolved.PerBucketRatePerSecond)
	assert.Equal(t, DefaultS3PerBucketBurst, resolved.PerBucketBurst)
	assert.Equal(t, DefaultS3PerBucketConcurrency, resolved.PerBucketMaxConcurrency)
}

func TestResolveS3EgressRequiresAnAbsoluteScratchDir(t *testing.T) {
	for _, dir := range []string{"", "  ", "scratch"} {
		cfg := validS3EgressConfig()
		cfg.ScratchDir = dir
		_, err := ResolveS3Egress(cfg)
		require.ErrorContains(t, err, "s3_egress.scratch_dir", dir)
	}
}

func TestResolveS3EgressRejectsInvalidRetry(t *testing.T) {
	cfg := validS3EgressConfig()
	cfg.Retry.Attempt1MaxSeconds = 0

	_, err := ResolveS3Egress(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "s3_egress.retry.attempt_1")
}

func TestResolveS3EgressRejectsInvalidPerBucketLimiter(t *testing.T) {
	cfg := validS3EgressConfig()
	cfg.PerBucketMaxConcurrency = 0

	_, err := ResolveS3Egress(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "s3_egress.per_bucket_max_concurrency")
}

func validS3EgressConfig() S3Egress {
	return S3Egress{
		NodeID:                  "s3-node",
		ScratchDir:              "/var/lib/corbie/archive/",
		MaxConcurrent:           1,
		AckWaitSeconds:          30,
		RequestTimeoutSeconds:   5,
		MaxPayloadBytes:         1024,
		PerBucketRatePerSecond:  DefaultS3PerBucketRate,
		PerBucketBurst:          DefaultS3PerBucketBurst,
		PerBucketMaxConcurrency: DefaultS3PerBucketConcurrency,
		Retry: SMTPEgressRetry{
			Attempt1MinSeconds: 1,
			Attempt1MaxSeconds: 2,
			Attempt2MinSeconds: 2,
			Attempt2MaxSeconds: 3,
			Attempt3MinSeconds: 3,
			Attempt3MaxSeconds: 4,
			Attempt4MinSeconds: 4,
			Attempt4MaxSeconds: 5,
			Attempt5MinSeconds: 5,
			Attempt5MaxSeconds: 6,
		},
	}
}
