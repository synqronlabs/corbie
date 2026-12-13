// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/stretchr/testify/require"
)

const testMailNotifySigningKey = "test-signing-key-that-is-long-enough"

func TestResolveMailNotifyRequiresAtLeastTwentyFiveHourTokenTTL(t *testing.T) {
	resolved, err := ResolveMailNotify(MailNotify{
		RawMessageBaseURL: "https://api.example.test",
		Signing:           HMACKeyRing{ActiveKID: "key-1", Keys: []HMACKey{{KID: "key-1", Secret: testMailNotifySigningKey}}},
	})

	require.NoError(t, err)
	require.Equal(t, 25*60*60, resolved.TokenTTLSeconds)
	require.Equal(t, DefaultRawMessageTokenIssuer, resolved.TokenIssuer)
	require.Equal(t, DefaultRawMessageTokenAudience, resolved.TokenAudience)
}

func TestResolveMailNotifyRejectsTokenTTLShorterThanRetention(t *testing.T) {
	_, err := ResolveMailNotify(MailNotify{
		RawMessageBaseURL: "https://api.example.test",
		TokenTTLSeconds:   24 * 60 * 60,
		Signing:           HMACKeyRing{ActiveKID: "key-1", Keys: []HMACKey{{KID: "key-1", Secret: testMailNotifySigningKey}}},
	})

	require.ErrorContains(t, err, "at least 25 hours")
}

func TestRejectInlineMailNotifySigningSecret(t *testing.T) {
	err := rejectInlineSecrets(App{MailNotify: MailNotify{
		Signing: HMACKeyRing{ActiveKID: "key-1", Keys: []HMACKey{{KID: "key-1", Secret: testMailNotifySigningKey}}},
	}})

	require.ErrorContains(t, err, "mail_notify.signing.keys[0].secret")
}

func TestResolveMailNotifyRejectsNonHTTPSRawMessageURL(t *testing.T) {
	_, err := ResolveMailNotify(MailNotify{
		RawMessageBaseURL: "http://api.example.test",
		Signing:           HMACKeyRing{ActiveKID: "key-1", Keys: []HMACKey{{KID: "key-1", Secret: testMailNotifySigningKey}}},
	})

	require.ErrorContains(t, err, "absolute https URL")
}

func TestMailNotifyTokenIdentityMatchesRawMessageVerifier(t *testing.T) {
	cfg, err := ResolveMailNotify(MailNotify{
		RawMessageBaseURL: "https://raw.example.test",
		Signing:           HMACKeyRing{ActiveKID: "test", Keys: []HMACKey{{KID: "test", Secret: testMailNotifySigningKey}}},
	})
	require.NoError(t, err)
	require.Equal(t, DefaultRawMessageTokenIssuer, cfg.TokenIssuer)
	require.Equal(t, DefaultRawMessageTokenAudience, cfg.TokenAudience)
}
