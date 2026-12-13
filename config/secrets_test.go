// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLocalSecretProviderResolvesServicePlaceholder(t *testing.T) {
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "config.local.secrets.yaml")
	err := os.WriteFile(secretFile, []byte(
		"services:\n"+
			"  smtp-egress:\n"+
			"    database:\n"+
			"      dsn: \"postgres://worker:secret@db:5432/app\"\n",
	), 0o600)
	require.NoError(t, err)

	provider, err := NewLocalSecretProvider(secretFile)
	require.NoError(t, err)

	value, err := provider.ReadSecret(context.Background(), SecretRef{
		Path:  "services/{service}/database",
		Field: "dsn",
	}, "smtp-egress")
	require.NoError(t, err)

	assert.Equal(t, "postgres://worker:secret@db:5432/app", value)
}
