// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package secrets

import (
	"testing"

	vaultapi "github.com/hashicorp/vault/api"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestVaultErrorClassification(t *testing.T) {
	notFound := &vaultapi.ResponseError{StatusCode: 404}
	require.ErrorIs(t, WrapReadError("missing", notFound), ErrNotFound)
	require.NoError(t, WrapDeleteError("missing", notFound))

	forbidden := &vaultapi.ResponseError{StatusCode: 403}
	err := WrapReadError("forbidden", forbidden)
	require.NotErrorIs(t, err, ErrNotFound)
	require.Error(t, err)
	assert.Error(t, WrapDeleteError("forbidden", forbidden))
}
