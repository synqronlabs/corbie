package config

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// APP_CONFIG_OVERLAY_FILE loads a second file on top of APP_CONFIG_FILE. It
// exists so the per-pool smtp-egress workers share one base config and override
// only the smtp_egress section, rather than duplicating the whole file per
// replica. These tests pin the merge and the fail-closed behavior.
func TestLoadOverlayFileOverridesOnlyTheNamedSection(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "config.yaml")
	overlay := filepath.Join(dir, "overlay.yaml")
	require.NoError(t, os.WriteFile(base, []byte(`
env: production
smtp_egress:
  node_id: base-node
  ehlo_hostname: system.egress.mxraven.email
  consume_smarthost: false
  owned_pools: []
s3_egress:
  node_id: base-s3
`), 0o600))
	require.NoError(t, os.WriteFile(overlay, []byte(`
smtp_egress:
  node_id: production-transactional-shared-v1
  ehlo_hostname: transactional.egress.mxraven.email
  owned_pools:
    - pool_id: f90ef464-869e-4ba9-bf36-82c66e815bef
      source_bindings:
        - public_address: 63.183.7.85
          bind_address: 10.40.0.241
`), 0o600))

	t.Setenv("APP_CONFIG_FILE", base)
	t.Setenv("APP_CONFIG_OVERLAY_FILE", overlay)

	cfg, err := Load(context.Background(), "")
	require.NoError(t, err)

	require.Equal(t, "production-transactional-shared-v1", cfg.SMTPEgress.NodeID)
	require.Equal(t, "transactional.egress.mxraven.email", cfg.SMTPEgress.EHLOHostname)
	require.Len(t, cfg.SMTPEgress.OwnedPools, 1)
	require.Equal(t, "f90ef464-869e-4ba9-bf36-82c66e815bef", cfg.SMTPEgress.OwnedPools[0].PoolID)
	require.Equal(t, "10.40.0.241", cfg.SMTPEgress.OwnedPools[0].SourceBindings[0].BindAddress)
	// A section the overlay does not name is retained from the base, and a key
	// the overlay omits keeps its base value rather than reverting to a default.
	require.Equal(t, "base-s3", cfg.S3Egress.NodeID)
	require.False(t, cfg.SMTPEgress.ConsumeSmarthost, "the base value must survive the overlay merge")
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
