// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"corbie.sh/config"
)

func TestBuilderFromConfigUsesActiveSigningKey(t *testing.T) {
	cfg := config.MailNotify{
		RawMessageBaseURL: "https://raw.example.test",
		TokenIssuer:       "corbie",
		TokenAudience:     "raw-message",
		TokenTTLSeconds:   int((25 * time.Hour).Seconds()),
		Signing: config.HMACKeyRing{
			ActiveKID: "current",
			Keys: []config.HMACKey{
				{KID: "old", Secret: "old-secret-that-is-long-enough-for-hmac"},
				{KID: "current", Secret: "current-secret-that-is-long-enough-for-hmac"},
			},
		},
	}

	builder, err := BuilderFromConfig(cfg)
	require.NoError(t, err)
	require.Equal(t, "current", builder.cfg.KeyID)
	require.Equal(t, []byte("current-secret-that-is-long-enough-for-hmac"), builder.cfg.SigningKey)
	require.Equal(t, 25*time.Hour, builder.cfg.TokenTTL)
}
