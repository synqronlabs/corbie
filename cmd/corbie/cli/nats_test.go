package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/natsauth"
)

func TestNatsCommandWritesTheThreeSecretFiles(t *testing.T) {
	t.Setenv("ISSUER_SEED", "")
	t.Setenv("XKEY_SEED", "")
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	env := Env{Program: "corbie", Stdout: &stdout, Stderr: &stderr}

	err := runNats(context.Background(), env, []string{"--output-dir", dir, "--env", "development"})
	require.NoError(t, err, stderr.String())

	for _, name := range []string{natsAuthFile, natsClientFile, natsCredsFile} {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		require.NoError(t, err, name)
		assert.Equal(t, os.FileMode(natsFileMode), info.Mode().Perm(), name)
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.NotEmpty(t, data, name)
	}

	auth, err := os.ReadFile(filepath.Join(dir, natsAuthFile))
	require.NoError(t, err)
	assert.Contains(t, string(auth), `user: "mta"`)
	assert.Contains(t, string(auth), `user: "nats-client-tier"`)
	assert.Contains(t, string(auth), `$JS.API.STREAM.CREATE.S3_EGRESS`)

	creds, err := os.ReadFile(filepath.Join(dir, natsCredsFile))
	require.NoError(t, err)
	assert.Contains(t, string(creds), "MTA_USERNAME=mta")
	assert.Contains(t, string(creds), "NATS_AUTH_CALLOUT_ISSUER_SEED=")
	assert.NotContains(t, string(creds), "NATS_AUTH_CALLOUT_ISSUER_SEED=\n")
}

func TestNatsCommandRequiresAClusterWithoutAnOutputDirectory(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	t.Setenv("KUBERNETES_SERVICE_PORT", "")
	var stdout, stderr bytes.Buffer
	err := runNats(context.Background(), Env{Program: "corbie", Stdout: &stdout, Stderr: &stderr}, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cluster")
}

func TestNatsCommandRendersAddedServiceUsers(t *testing.T) {
	t.Setenv("ISSUER_SEED", "")
	t.Setenv("XKEY_SEED", "")
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	env := Env{Program: "corbie", Stdout: &stdout, Stderr: &stderr}
	cmd := natsCommand([]natsauth.ServiceUser{{Name: "worker-x", Publish: []string{"a.b"}}})

	require.NoError(t, cmd.Run(context.Background(), env, []string{"--output-dir", dir}), stderr.String())
	auth, err := os.ReadFile(filepath.Join(dir, natsAuthFile))
	require.NoError(t, err)
	assert.Contains(t, string(auth), `user: "worker-x"`)
	creds, err := os.ReadFile(filepath.Join(dir, natsCredsFile))
	require.NoError(t, err)
	assert.Contains(t, string(creds), "WORKER_X_USERNAME=worker-x")
}

func TestNatsCommandRefusesAnInvalidServiceUser(t *testing.T) {
	var stdout, stderr bytes.Buffer
	cmd := natsCommand([]natsauth.ServiceUser{{Name: "mta", Publish: []string{"a.b"}}})
	err := cmd.Run(context.Background(), Env{Program: "corbie", Stdout: &stdout, Stderr: &stderr}, []string{"--output-dir", t.TempDir()})
	require.Error(t, err)
}
