// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveRawMessageHTTPNormalizesAndDefaults(t *testing.T) {
	cfg := validRawMessageHTTPConfig()
	cfg.Addr = "  :18083  "
	cfg.ReadTimeoutSeconds = 0
	cfg.WriteTimeoutSeconds = 0
	cfg.ShutdownTimeoutSeconds = 0
	cfg.TokenIssuer = ""
	cfg.TokenAudience = ""
	cfg.MaxPayloadBytes = 0

	resolved, err := ResolveRawMessageHTTP(cfg)
	require.NoError(t, err)

	assert.Equal(t, ":18083", resolved.Addr)
	assert.Equal(t, DefaultRawMessageReadTimeout, resolved.ReadTimeoutSeconds)
	assert.Equal(t, DefaultRawMessageWriteTimeout, resolved.WriteTimeoutSeconds)
	assert.Equal(t, DefaultRawMessageShutdownTimeout, resolved.ShutdownTimeoutSeconds)
	assert.Equal(t, DefaultRawMessageTokenIssuer, resolved.TokenIssuer)
	assert.Equal(t, DefaultRawMessageTokenAudience, resolved.TokenAudience)
	assert.EqualValues(t, DefaultRawMessageMaxPayloadBytes, resolved.MaxPayloadBytes)
}

func TestResolveRawMessageHTTPRejectsMissingSigningKey(t *testing.T) {
	cfg := validRawMessageHTTPConfig()
	cfg.Signing.ActiveKID = "missing"

	_, err := ResolveRawMessageHTTP(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "raw_message.signing.active_kid")
}

func TestResolveRawMessageHTTPRejectsProductionPlaceholderSecret(t *testing.T) {
	cfg := validRawMessageHTTPConfig()
	cfg.Signing.Keys[0].Secret = "local-dev-raw-message-signing-secret-change-me"

	_, err := ResolveRawMessageHTTPForEnv("production", cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "development placeholder")
}

func validRawMessageHTTPConfig() RawMessageHTTP {
	return RawMessageHTTP{
		Addr:                   ":8083",
		ReadTimeoutSeconds:     5,
		WriteTimeoutSeconds:    30,
		ShutdownTimeoutSeconds: 5,
		TokenIssuer:            DefaultRawMessageTokenIssuer,
		TokenAudience:          DefaultRawMessageTokenAudience,
		MaxPayloadBytes:        1024,
		Signing: HMACKeyRing{
			ActiveKID: "k1",
			Keys: []HMACKey{
				{KID: "k1", Secret: "0123456789abcdef0123456789abcdef"},
			},
		},
	}
}
