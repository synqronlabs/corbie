// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package passkey

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The W3C WebAuthn test vectors for ES256 with the none attestation format. Registration and
// sign-in use the same credential: the credential ID and public key match, so a credential stored
// from registration validates the assertion.
const (
	vectorRPIDHash              = "bfabc37432958b063360d3ad6461c9c4735ae7f8edd46592a5e0f01452b2e4b5"
	vectorCredentialID          = "f91f391db4c9b2fde0ea70189cba3fb63f579ba6122b33ad94ff3ec330084be4"
	vectorRegistrationChallenge = "00c30fb78531c464d2b6771dab8d7b603c01162f2fa486bea70f283ae556e130"
	vectorLoginChallenge        = "39c0e7521417ba54d43e8dc95174f423dee9bf3cd804ff6d65c857c9abf4d408"
)

func registrationVector(t *testing.T) (body []byte, challenge string, credentialID []byte) {
	t.Helper()
	const (
		attestationObjectHex = "a363666d74646e6f6e656761747453746d74a068617574684461746158a4bfabc37432958b063360d3ad6461c9c4735ae7f8edd46592a5e0f01452b2e4b559000000008446ccb9ab1db374750b2367ff6f3a1f0020f91f391db4c9b2fde0ea70189cba3fb63f579ba6122b33ad94ff3ec330084be4a5010203262001215820afefa16f97ca9b2d23eb86ccb64098d20db90856062eb249c33a9b672f26df61225820930a56b87a2fca66334b03458abf879717c12cc68ed73290af2e2664796b9220"
		clientDataJSONHex    = "7b2274797065223a22776562617574686e2e637265617465222c226368616c6c656e6765223a22414d4d507434557878475453746e63647134313759447742466938767049612d7077386f4f755657345441222c226f726967696e223a2268747470733a2f2f6578616d706c652e6f7267222c2263726f73734f726967696e223a66616c73652c22657874726144617461223a22636c69656e74446174614a534f4e206d617920626520657874656e6465642077697468206164646974696f6e616c206669656c647320696e20746865206675747572652c207375636820617320746869733a20426b5165446a646354427258426941774a544c453551227d"
	)
	credentialID = decodeHex(t, vectorCredentialID)
	challenge = base64.RawURLEncoding.EncodeToString(decodeHex(t, vectorRegistrationChallenge))

	// User verification is required by Corbie, while the published vector has UP, BE, BS, and AT.
	attestationObject := strings.Replace(attestationObjectHex, vectorRPIDHash+"59", vectorRPIDHash+"5d", 1)
	require.NotEqual(t, attestationObjectHex, attestationObject)

	id := base64.RawURLEncoding.EncodeToString(credentialID)
	body, err := json.Marshal(map[string]any{
		"id": id, "rawId": id, "type": "public-key",
		"response": map[string]any{
			"attestationObject": base64.RawURLEncoding.EncodeToString(decodeHex(t, attestationObject)),
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(decodeHex(t, clientDataJSONHex)),
		},
	})
	require.NoError(t, err)
	return body, challenge, credentialID
}

func loginVector(t *testing.T, userID []byte) (body []byte, challenge string) {
	t.Helper()
	const (
		authenticatorDataHex = "bfabc37432958b063360d3ad6461c9c4735ae7f8edd46592a5e0f01452b2e4b51900000000"
		clientDataJSONHex    = "7b2274797065223a22776562617574686e2e676574222c226368616c6c656e6765223a224f63446e55685158756c5455506f334a5558543049393770767a7a59425039745a63685879617630314167222c226f726967696e223a2268747470733a2f2f6578616d706c652e6f7267222c2263726f73734f726967696e223a66616c73657d"
		signatureHex         = "3046022100f50a4e2e4409249c4a853ba361282f09841df4dd4547a13a87780218deffcd380221008480ac0f0b93538174f575bf11a1dd5d78c6e486013f937295ea13653e331e87"
	)
	challenge = base64.RawURLEncoding.EncodeToString(decodeHex(t, vectorLoginChallenge))
	id := base64.RawURLEncoding.EncodeToString(decodeHex(t, vectorCredentialID))
	body, err := json.Marshal(map[string]any{
		"id": id, "rawId": id, "type": "public-key",
		"response": map[string]any{
			"authenticatorData": base64.RawURLEncoding.EncodeToString(decodeHex(t, authenticatorDataHex)),
			"clientDataJSON":    base64.RawURLEncoding.EncodeToString(decodeHex(t, clientDataJSONHex)),
			"signature":         base64.RawURLEncoding.EncodeToString(decodeHex(t, signatureHex)),
			"userHandle":        base64.RawURLEncoding.EncodeToString(userID),
		},
	})
	require.NoError(t, err)
	return body, challenge
}

func decodeHex(t *testing.T, value string) []byte {
	t.Helper()
	raw, err := hex.DecodeString(value)
	require.NoError(t, err)
	return raw
}
