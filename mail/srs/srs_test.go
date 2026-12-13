// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package srs

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestForwardOpaqueIsCompactDeterministicAndValidated(t *testing.T) {
	now := time.Date(2026, time.September, 4, 12, 0, 0, 0, time.UTC)
	rewriter, err := New("forward.example", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)
	original := strings.Repeat("a", 64) + "@" + strings.Repeat("d", 60) + "." + strings.Repeat("e", 60) + ".example"

	first, firstHash, err := rewriter.ForwardOpaque(original, "tenant/task", now)
	require.NoError(t, err)
	second, secondHash, err := rewriter.ForwardOpaque(original, "tenant/task", now)
	require.NoError(t, err)
	assert.Equal(t, first, second)
	assert.Equal(t, firstHash, secondHash)
	assert.LessOrEqual(t, len(strings.SplitN(first, "@", 2)[0]), 64)

	validatedHash, err := rewriter.ValidateOpaque(first, now.Add(20*24*time.Hour))
	require.NoError(t, err)
	assert.Equal(t, firstHash, validatedHash)
}

func TestForwardOpaqueSeparatesContexts(t *testing.T) {
	now := time.Date(2026, time.September, 4, 12, 0, 0, 0, time.UTC)
	rewriter, err := New("forward.example", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)

	first, _, err := rewriter.ForwardOpaque("sender@example.net", "tenant-one/task", now)
	require.NoError(t, err)
	second, _, err := rewriter.ForwardOpaque("sender@example.net", "tenant-two/task", now)
	require.NoError(t, err)
	assert.NotEqual(t, first, second)
}

func TestForwardOpaquePreservesNullReversePaths(t *testing.T) {
	rewriter, err := New("forward.example", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)

	for _, address := range []string{"", "<>"} {
		forwarded, tokenHash, forwardErr := rewriter.ForwardOpaque(address, "tenant/task", time.Now())
		require.NoError(t, forwardErr)
		assert.Equal(t, address, forwarded)
		assert.Nil(t, tokenHash)
	}
}

func TestValidateOpaqueAcceptsRetiredSecret(t *testing.T) {
	now := time.Date(2026, time.September, 4, 12, 0, 0, 0, time.UTC)
	oldSecret := []byte(strings.Repeat("a", 32))
	old, err := New("forward.example", oldSecret)
	require.NoError(t, err)
	address, tokenHash, err := old.ForwardOpaque("sender@example.net", "tenant/task", now)
	require.NoError(t, err)

	rotated, err := New("forward.example", []byte(strings.Repeat("b", 32)), oldSecret)
	require.NoError(t, err)
	validatedHash, err := rotated.ValidateOpaque(address, now)
	require.NoError(t, err)
	assert.Equal(t, tokenHash, validatedHash)
}

func TestValidateOpaqueRejectsExpiredAndTamperedAddresses(t *testing.T) {
	now := time.Date(2026, time.September, 4, 12, 0, 0, 0, time.UTC)
	rewriter, err := New("forward.example", []byte(strings.Repeat("a", 32)))
	require.NoError(t, err)
	address, _, err := rewriter.ForwardOpaque("sender@example.net", "tenant/task", now)
	require.NoError(t, err)

	_, err = rewriter.ValidateOpaque(address, now.Add(22*24*time.Hour))
	require.ErrorContains(t, err, "expired")

	tampered := strings.Replace(address, "=R=", "=R=x", 1)
	_, err = rewriter.ValidateOpaque(tampered, now)
	assert.ErrorContains(t, err, "signature is invalid")
}
