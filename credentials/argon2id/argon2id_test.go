// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package argon2id_test

import (
	"encoding/base64"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/credentials/argon2id"
)

func TestHashAndVerify(t *testing.T) {
	encodedHash, err := argon2id.Hash("crb_test_secret")
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(encodedHash, "$argon2id$"))

	verified, err := argon2id.Verify("crb_test_secret", encodedHash)
	require.NoError(t, err)
	assert.True(t, verified)

	verified, err = argon2id.Verify("wrong-secret", encodedHash)
	require.NoError(t, err)
	assert.False(t, verified)
}

func TestHashRejectsEmptySecret(t *testing.T) {
	_, err := argon2id.Hash("")
	require.Error(t, err)
}

func TestVerifyRejectsMalformedHash(t *testing.T) {
	_, err := argon2id.Verify("crb_test_secret", "$argon2id$v=19$m=65536,t=3,p=4$%%%%$%%%%")
	require.Error(t, err)
}

func TestVerifyRejectsOversizedSalt(t *testing.T) {
	salt := base64.RawStdEncoding.EncodeToString(make([]byte, 65536))
	checksum := base64.RawStdEncoding.EncodeToString(make([]byte, 32))

	_, err := argon2id.Verify("crb_test_secret", "$argon2id$v=19$m=65536,t=3,p=4$"+salt+"$"+checksum)
	require.Error(t, err)
	assert.ErrorContains(t, err, "salt length")
}
