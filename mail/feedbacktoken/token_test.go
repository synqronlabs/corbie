package feedbacktoken

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
)

func TestDeliveryTokenRoundTrip(t *testing.T) {
	signer, err := NewSigner(config.SMTPFeedbackOneClick{
		BaseURL:       "https://feedback.example.test",
		TokenIssuer:   "issuer",
		TokenAudience: "audience",
		Signing: config.HMACKeyRing{
			ActiveKID: "kid",
			Keys:      []config.HMACKey{{KID: "kid", Secret: "secret"}},
		},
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
