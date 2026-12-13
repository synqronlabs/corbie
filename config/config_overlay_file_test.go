// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// APP_CONFIG_OVERLAY_FILE loads a second file on top of APP_CONFIG_FILE, so replicas that share one
// base config, such as edge agents, override only their own section rather than duplicating the
// whole file. These tests pin the merge and the fail-closed behavior.
func TestLoadOverlayFileOverridesOnlyTheNamedSection(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.yaml")
	overlay := filepath.Join(dir, "overlay.yaml")
	require.NoError(t, os.WriteFile(base, []byte(`
env: production
edge:
  agent_id: 00000000-0000-4000-8000-000000000001
  data_dir: /var/lib/corbie/edge
  max_concurrent: 128
  binds: []
s3_egress:
  node_id: base-s3
`), 0o600))
	require.NoError(t, os.WriteFile(overlay, []byte(`
edge:
  agent_id: f90ef464-869e-4ba9-bf36-82c66e815bef
  data_dir: /srv/edge
  binds:
    - public: 63.183.7.85
      bind: 10.40.0.241
`), 0o600))

	t.Setenv("APP_CONFIG_FILE", base)
	t.Setenv("APP_CONFIG_OVERLAY_FILE", overlay)

	cfg, err := Load(context.Background(), "")
	require.NoError(t, err)

	require.Equal(t, "f90ef464-869e-4ba9-bf36-82c66e815bef", cfg.Edge.AgentID)
	require.Equal(t, "/srv/edge", cfg.Edge.DataDir)
	require.Len(t, cfg.Edge.Binds, 1)
	require.Equal(t, "63.183.7.85", cfg.Edge.Binds[0].Public)
	require.Equal(t, "10.40.0.241", cfg.Edge.Binds[0].Bind)
	// A section the overlay does not name is retained from the base, and a key
	// the overlay omits keeps its base value rather than reverting to a default.
	require.Equal(t, "base-s3", cfg.S3Egress.NodeID)
	require.Equal(t, 128, cfg.Edge.MaxConcurrent, "the base value must survive the overlay merge")
}

func TestLoadOverlayFileMustExistWhenSet(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(base, []byte("env: production\n"), 0o600))

	t.Setenv("APP_CONFIG_FILE", base)
	t.Setenv("APP_CONFIG_OVERLAY_FILE", filepath.Join(dir, "missing.yaml"))

	_, err := Load(context.Background(), "")
	require.Error(t, err, "a configured overlay must not be silently ignored")
}
