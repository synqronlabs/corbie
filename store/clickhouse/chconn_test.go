// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package clickhouse

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const secureDSN = "clickhouse://user:pass@clickhouse.example.svc.cluster.local:9440?secure=true"
const insecureDSN = "clickhouse://user:pass@clickhouse.example.svc.cluster.local:9000"

// The driver's DSN parser cannot carry a private CA, so a CA supplied against an
// insecure DSN would be silently unused and the connection would stay plaintext.
func TestOptionsRejectsCAWithoutSecureDSN(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caFile, []byte("not-a-cert"), 0o600))

	_, err := Options(insecureDSN, caFile)
	require.Error(t, err)
	assert.ErrorContains(t, err, "requires a secure DSN")
}

func TestOptionsRequiresReadableCA(t *testing.T) {
	_, err := Options(secureDSN, filepath.Join(t.TempDir(), "missing.crt"))
	require.Error(t, err)
	assert.ErrorContains(t, err, "read clickhouse CA file")
}

func TestOptionsRejectsCAWithoutCertificates(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caFile, []byte("not-a-cert"), 0o600))

	_, err := Options(secureDSN, caFile)
	require.Error(t, err)
	assert.ErrorContains(t, err, "no PEM certificates")
}

func TestOptionsTrustsTheProvidedCA(t *testing.T) {
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	require.NoError(t, os.WriteFile(caFile, []byte(testCACertificate), 0o600))

	opts, err := Options(secureDSN, caFile)
	require.NoError(t, err)
	require.NotNil(t, opts.TLS)
	require.NotNil(t, opts.TLS.RootCAs)

	// An insecure DSN with no CA stays on the system trust store.
	plain, err := Options(insecureDSN, "")
	require.NoError(t, err)
	assert.Nil(t, plain.TLS)
}

// A self-signed certificate is enough: the parser only needs valid PEM that
// appends to the pool.
const testCACertificate = `-----BEGIN CERTIFICATE-----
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
