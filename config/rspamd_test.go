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

func TestLoadRejectsInlineRspamdControllerCredential(t *testing.T) {
	t.Setenv("APP_ENV", "development")
	path := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(path, []byte("rspamd:\n  controller_password: forbidden-inline-secret\n"), 0o600))
	_, err := Load(context.Background(), path)
	require.ErrorContains(t, err, "rspamd.controller_password")
	require.NotContains(t, err.Error(), "forbidden-inline-secret")
}

func TestResolveRspamdTrimsTLSCA(t *testing.T) {
	cfg, err := ResolveRspamd(Rspamd{TLSCAFile: " /etc/rspamd/ca.crt "})
	require.NoError(t, err)
	require.Equal(t, "/etc/rspamd/ca.crt", cfg.TLSCAFile)
	_, err = ResolveRspamdSecrets(context.Background(), nil, "smtp-feedback", Rspamd{ControllerPasswordRef: SecretRef{Path: "services/{service}/rspamd", Field: "controller_password"}})
	require.ErrorContains(t, err, "secret provider is nil")
}

func TestResolveRspamd_NormalizesWhitespaceAndDefaults(t *testing.T) {
	resolved, err := ResolveRspamd(Rspamd{
		Enabled:        true,
		Addr:           "  http://localhost:21332  ",
		ControllerAddr: "  http://localhost:21334  ",
	})
	require.NoError(t, err)

	assert.True(t, resolved.Enabled)
	assert.Equal(t, "http://localhost:21332", resolved.Addr)
	assert.Equal(t, "http://localhost:21334", resolved.ControllerAddr)
	assert.Equal(t, DefaultRspamdTimeoutSeconds, resolved.TimeoutSeconds)
}
