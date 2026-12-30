// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package spool

import (
	"crypto/sha256"
	"encoding/base64"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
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

func TestJetStreamAPIPrefix(t *testing.T) {
	cases := map[string]struct {
		opts jetstream.JetStreamOptions
		want string
	}{
		"default":                 {opts: jetstream.JetStreamOptions{}, want: "$JS.API."},
		"prefix without dot":      {opts: jetstream.JetStreamOptions{APIPrefix: "custom"}, want: "custom."},
		"prefix with dot":         {opts: jetstream.JetStreamOptions{APIPrefix: "custom."}, want: "custom."},
		"domain":                  {opts: jetstream.JetStreamOptions{Domain: "corbie"}, want: "$JS.corbie.API."},
		"prefix wins over domain": {opts: jetstream.JetStreamOptions{APIPrefix: "custom", Domain: "corbie"}, want: "custom."},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, jetStreamAPIPrefix(tc.opts))
		})
	}
}

func TestMetadataSubjectEncodesTheSpoolKey(t *testing.T) {
	key := "11111111-1111-1111-1111-111111111111/2026-11-30/22222222-2222-2222-2222-222222222222"
	got := metadataSubject(key)
	assert.Equal(t, "$O.SPOOL.M."+base64.URLEncoding.EncodeToString([]byte(key)), got)
}

func TestMetadataAPIErrorMapsNotFound(t *testing.T) {
	require.NoError(t, metadataAPIError(nil))
	require.ErrorIs(t, metadataAPIError(&jetstream.APIError{ErrorCode: jetstream.JSErrCodeMessageNotFound}), jetstream.ErrObjectNotFound)
	require.ErrorIs(t, metadataAPIError(&jetstream.APIError{ErrorCode: jetstream.JSErrCodeStreamNotFound}), jetstream.ErrBucketNotFound)
	other := &jetstream.APIError{Code: 500, ErrorCode: 9999, Description: "boom"}
	require.ErrorIs(t, metadataAPIError(other), other)
}
