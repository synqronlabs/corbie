// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package spool

import (
	"crypto/sha256"
	"encoding/base64"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBucketConfigRequiresBothBudgets(t *testing.T) {
	valid := BucketConfig{MaxAge: time.Hour, MaxBytes: 1 << 30, Replicas: 3}
	require.NoError(t, valid.validate())
	for name, cfg := range map[string]BucketConfig{
		"no max age":   {MaxBytes: 1 << 30, Replicas: 1},
		"no max bytes": {MaxAge: time.Hour, Replicas: 1},
		"two replicas": {MaxAge: time.Hour, MaxBytes: 1 << 30, Replicas: 2},
	} {
		t.Run(name, func(t *testing.T) {
			assert.Error(t, cfg.validate())
		})
	}
}

func TestParseDigestReadsTheObjectStoreDigest(t *testing.T) {
	sum := sha256.Sum256([]byte("message"))
	got, err := parseDigest("SHA-256=" + base64.URLEncoding.EncodeToString(sum[:]))
	require.NoError(t, err)
	assert.Equal(t, sum[:], got)

	for _, value := range []string{"", "MD5=abc", "SHA-256=not base64!", "SHA-256=" + base64.URLEncoding.EncodeToString([]byte("short"))} {
		_, err := parseDigest(value)
		assert.Error(t, err, value)
	}
}
