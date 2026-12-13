// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An empty CA leaves TLS off so the plaintext development and staging listeners
// keep working.
func TestValkeyTLSConfigDisabledWithoutCA(t *testing.T) {
	cfg, err := ValkeyTLSConfig("", "")
	require.NoError(t, err)
	assert.Nil(t, cfg)
}

func TestValkeyTLSConfigRejectsServerNameWithoutCA(t *testing.T) {
	_, err := ValkeyTLSConfig("", "valkey.example")
	require.ErrorContains(t, err, "requires tls_ca_file")
}

func TestValkeyTLSConfigRequiresReadableCA(t *testing.T) {
	_, err := ValkeyTLSConfig(filepath.Join(t.TempDir(), "missing.crt"), "")
	require.Error(t, err)
	assert.ErrorContains(t, err, "read valkey CA file")
}

func TestValkeyTLSConfigRejectsCAWithoutCertificates(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caFile, []byte("not-a-cert"), 0o600))

	_, err := ValkeyTLSConfig(caFile, "")
	require.Error(t, err)
	assert.ErrorContains(t, err, "no PEM certificates")
}

func TestValkeyTLSConfigCarriesServerName(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caFile, []byte(testCACert), 0o600))

	cfg, err := ValkeyTLSConfig(caFile, "  valkey.corbie-production.svc.cluster.local  ")
	require.NoError(t, err)
	require.NotNil(t, cfg)
	assert.Equal(t, "valkey.corbie-production.svc.cluster.local", cfg.ServerName)
	assert.NotNil(t, cfg.RootCAs)
}

// A self-signed certificate is enough: the parser only needs valid PEM that
// appends to the pool.
const testCACert = `-----BEGIN CERTIFICATE-----
MIIBhTCCASugAwIBAgIQIRi6zePL6mKjOipn+dNuaTAKBggqhkjOPQQDAjASMRAw
DgYDVQQKEwdBY21lIENvMB4XDTE3MTAyMDE5NDMwNloXDTE4MTAyMDE5NDMwNlow
EjEQMA4GA1UEChMHQWNtZSBDbzBZMBMGByqGSM49AgEGCCqGSM49AwEHA0IABD0d
7VNhbWvZLWPuj/RtHFjvtJBEwOkhbN/BnnE8rnZR8+sbwnc/KhCk3FhnpHZnQz7B
5aETbbIgmuvewdjvSBSjYzBhMA4GA1UdDwEB/wQEAwICpDATBgNVHSUEDDAKBggr
BgEFBQcDATAPBgNVHRMBAf8EBTADAQH/MCkGA1UdEQQiMCCCDmxvY2FsaG9zdDo1
NDUzgg4xMjcuMC4wLjE6NTQ1MzAKBggqhkjOPQQDAgNIADBFAiEA2zpJEPQyz6/l
Wf86aX6PepsntZv2GYlA5UpabfT2EZICICpJ5h/iI+i341gBmLiAFQOyTDT+/wQc
6MF9+Yw1Yy0t
-----END CERTIFICATE-----`
