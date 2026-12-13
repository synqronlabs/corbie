// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package passkey

import (
	"testing"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/stretchr/testify/require"
)

// The ceremony's public_key is what the browser passes to navigator.credentials: the inner
// options, with nested objects intact.
func TestCeremonyOptionsAreTheInnerWebAuthnOptions(t *testing.T) {
	assertion := &protocol.CredentialAssertion{Response: protocol.PublicKeyCredentialRequestOptions{
		Challenge:          protocol.URLEncodedBase64("challenge-bytes"),
		RelyingPartyID:     "staging.corbie.sh",
		AllowedCredentials: []protocol.CredentialDescriptor{{Type: protocol.PublicKeyCredentialType, CredentialID: []byte("id")}},
	}}
	options, err := freeform(assertion.Response)
	require.NoError(t, err)
	require.Contains(t, options, "challenge")
	require.JSONEq(t, `"staging.corbie.sh"`, string(options["rpId"]))
	require.JSONEq(t, `[{"type":"public-key","id":"aWQ"}]`, string(options["allowCredentials"]))
	require.NotContains(t, options, "publicKey")

	creation := &protocol.CredentialCreation{Response: protocol.PublicKeyCredentialCreationOptions{
		Challenge:    protocol.URLEncodedBase64("challenge-bytes"),
		RelyingParty: protocol.RelyingPartyEntity{ID: "staging.corbie.sh", CredentialEntity: protocol.CredentialEntity{Name: "Corbie"}},
	}}
	options, err = freeform(creation.Response)
	require.NoError(t, err)
	require.JSONEq(t, `{"name":"Corbie","id":"staging.corbie.sh"}`, string(options["rp"]))
}
