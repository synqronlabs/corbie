// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bcrypt_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	xbcrypt "golang.org/x/crypto/bcrypt"

	bcrypthash "corbie.sh/credentials/bcrypt"
)

func TestHashUsesDefaultCost(t *testing.T) {
	encodedHash, err := bcrypthash.Hash("crb_test_secret")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(encodedHash, "$2"))

	cost, err := xbcrypt.Cost([]byte(encodedHash))
	require.NoError(t, err)
	assert.Equal(t, bcrypthash.DefaultCost, cost)
}

func TestHashAndVerify(t *testing.T) {
	encodedHash, err := bcrypthash.HashWithCost("crb_test_secret", 4)
	require.NoError(t, err)

	verified, err := bcrypthash.Verify("crb_test_secret", encodedHash)
	require.NoError(t, err)
	assert.True(t, verified)

	verified, err = bcrypthash.Verify("wrong-secret", encodedHash)
	require.NoError(t, err)
	assert.False(t, verified)
}

func TestHashRejectsEmptySecret(t *testing.T) {
	_, err := bcrypthash.Hash("")
	require.Error(t, err)
}

func TestVerifyRejectsMalformedHash(t *testing.T) {
	_, err := bcrypthash.Verify("crb_test_secret", "not-a-bcrypt-hash")
	require.Error(t, err)
}
