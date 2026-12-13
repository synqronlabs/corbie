// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tlspolicy

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParsePolicy(t *testing.T) {
	policy, err := parsePolicy([]byte("version: STSv1\nmode: enforce\nmx: mx1.example.test\nmx: mx2.example.test\nmax_age: 86400\n"))
	require.NoError(t, err)
	assert.Equal(t, ModeEnforce, policy.Mode)
	assert.True(t, policy.Allows("MX1.example.test."))
	assert.False(t, policy.Allows("mx3.example.test"))
	assert.Equal(t, 24*time.Hour, policy.MaxAge)
}

func TestParsePolicyRefusesAnUnknownVersionOrMode(t *testing.T) {
	_, err := parsePolicy([]byte("version: STSv2\nmode: enforce\nmx: mx.example.test\nmax_age: 60\n"))
	require.Error(t, err)
	_, err = parsePolicy([]byte("version: STSv1\nmode: sometimes\nmx: mx.example.test\nmax_age: 60\n"))
	require.Error(t, err)
}

func TestVerifyMatchesDANEEE(t *testing.T) {
	state := peerState(t)
	spki := state.PeerCertificates[0].RawSubjectPublicKeyInfo
	sum := sha256.Sum256(spki)
	records := []Record{{Usage: 3, Selector: 1, Matching: 1, Certificate: sum[:]}}

	require.NoError(t, Verify(records, state))
	assert.True(t, NeedsInsecureSkipVerify(records))
}

func TestVerifyRefusesAMismatchAndUnsupportedUsage(t *testing.T) {
	state := peerState(t)
	records := []Record{{Usage: 3, Selector: 1, Matching: 1, Certificate: []byte("wrong")}}
	require.ErrorIs(t, Verify(records, state), ErrNoMatchingTLSA)

	records = []Record{{Usage: 2, Selector: 1, Matching: 1, Certificate: []byte("trust anchor")}}
	require.ErrorIs(t, Verify(records, state), ErrUnsupportedTLSA)
	assert.False(t, NeedsInsecureSkipVerify(records))
}

func peerState(t *testing.T) tls.ConnectionState {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"mx.example.test"}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	cert, err := x509.ParseCertificate(der)
	require.NoError(t, err)
	return tls.ConnectionState{PeerCertificates: []*x509.Certificate{cert}}
}
