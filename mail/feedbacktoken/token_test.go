// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedbacktoken

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDeliveryTokenRoundTrip(t *testing.T) {
	signer, err := NewSigner(Options{
		BaseURL:       "https://feedback.example.test",
		TokenIssuer:   "issuer",
		TokenAudience: "audience",
		ActiveKID:     "kid",
		Keys:          []Key{{KID: "kid", Secret: "secret"}},
	})
	require.NoError(t, err)

	token, tokenHash, err := signer.NewDeliveryToken()
	require.NoError(t, err)
	require.NotEmpty(t, tokenHash)
	require.NoError(t, signer.VerifyDeliveryToken(token))
	assert.Equal(t, tokenHash, DeliveryTokenHash(token))

	address := BounceAddress(token, "Example.Test")
	assert.Equal(t, token, DeliveryTokenFromAddress(address))
	assert.Error(t, signer.VerifyDeliveryToken(token+"x"))
}

func TestNewSignerDefaultsTheTokenTTL(t *testing.T) {
	signer, err := NewSigner(Options{ActiveKID: "kid", Keys: []Key{{KID: "kid", Secret: "secret"}}})
	require.NoError(t, err)
	assert.Equal(t, DefaultTokenTTLSeconds*time.Second, signer.TokenTTL())
}
