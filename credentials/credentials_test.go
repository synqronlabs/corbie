// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package credentials_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/credentials"
	"corbie.sh/credentials/argon2id"
	bcrypthash "corbie.sh/credentials/bcrypt"
)

func TestHashUsesArgon2idByDefault(t *testing.T) {
	encodedHash, err := credentials.Hash("crb_test_secret")
	require.NoError(t, err)

	algorithm, err := credentials.DetectAlgorithm(encodedHash)
	require.NoError(t, err)
	assert.Equal(t, credentials.DefaultAlgorithm, algorithm)
}

func TestVerifyDispatchesToSupportedAlgorithms(t *testing.T) {
	argonHash, err := argon2id.Hash("crb_test_secret")
	require.NoError(t, err)

	verified, err := credentials.Verify("crb_test_secret", argonHash)
	require.NoError(t, err)
	assert.True(t, verified)

	bcryptHash, err := bcrypthash.HashWithCost("crb_test_secret", 4)
	require.NoError(t, err)

	verified, err = credentials.Verify("crb_test_secret", bcryptHash)
	require.NoError(t, err)
	assert.True(t, verified)
}

func TestDetectAlgorithmRejectsUnsupportedHash(t *testing.T) {
	_, err := credentials.DetectAlgorithm("sha256:deadbeef")
	require.Error(t, err)
}

func TestHashWithAlgorithmRejectsUnsupportedAlgorithm(t *testing.T) {
	_, err := credentials.HashWithAlgorithm("crb_test_secret", credentials.Algorithm("scrypt"))
	require.Error(t, err)
}
