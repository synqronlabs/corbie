// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConnectionOptionsConfigureTLSAndAuthentication(t *testing.T) {
	caFile := writeTestCA(t)
	opts, err := connectionOptions(ConnectionConfig{
		TLSCAFile:     caFile,
		TLSServerName: "nats.staging.internal",
		InboxPrefix:   "_INBOX.corbie.service-user",
		Username:      "service-user",
		Password:      "service-password",
	})
	require.NoError(t, err)

	actual := nats.GetDefaultOptions()
	for _, opt := range opts {
		require.NoError(t, opt(&actual))
	}
	assert.Equal(t, "service-user", actual.User)
	assert.Equal(t, "service-password", actual.Password)
	assert.Equal(t, "_INBOX.corbie.service-user", actual.InboxPrefix)
	assert.True(t, actual.Secure)
	require.NotNil(t, actual.TLSConfig)
	assert.Equal(t, "nats.staging.internal", actual.TLSConfig.ServerName)
	assert.Equal(t, uint16(tls.VersionTLS12), actual.TLSConfig.MinVersion)
	assert.NotNil(t, actual.TLSConfig.RootCAs)
}

func TestConnectionOptionsRejectInvalidInboxPrefix(t *testing.T) {
	_, err := connectionOptions(ConnectionConfig{InboxPrefix: "_INBOX.corbie.*"})
	require.Error(t, err)
	assert.ErrorContains(t, err, "invalid NATS inbox prefix")
}

func TestConnectionOptionsRejectConflictingAuthentication(t *testing.T) {
	_, err := connectionOptions(ConnectionConfig{
		CredsFile: "service.creds",
		Username:  "service-user",
		Password:  "service-password",
	})
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "service-password")
}

func TestConnectionErrorRedactsURLCredentials(t *testing.T) {
	err := connectionError(
		"nats://service-user:service-password@nats.internal:4222?token=secret-token",
		errors.New("dial failed for service-user using service-password and secret-token"),
	)

	assert.NotContains(t, err.Error(), "service-user")
	assert.NotContains(t, err.Error(), "service-password")
	assert.NotContains(t, err.Error(), "secret-token")
	assert.Contains(t, err.Error(), "nats://nats.internal:4222")
}

func writeTestCA(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}, &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}, &key.PublicKey, key)
	require.NoError(t, err)

	path := filepath.Join(t.TempDir(), "ca.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	return path
}
