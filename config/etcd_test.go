// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveEtcd_NormalizesAndDefaults(t *testing.T) {
	resolved, err := ResolveEtcd(Etcd{
		Endpoints:     []string{"  http://localhost:2379  ", ""},
		Username:      "  dev  ",
		Password:      "  secret  ",
		DNSPathPrefix: "skydns/",
	})
	require.NoError(t, err)

	assert.Equal(t, []string{"http://localhost:2379"}, resolved.Endpoints)
	assert.Equal(t, "dev", resolved.Username)
	assert.Equal(t, "secret", resolved.Password)
	assert.Equal(t, 5, resolved.DialTimeoutSeconds)
	assert.Equal(t, "/skydns", resolved.DNSPathPrefix)
	assert.Empty(t, resolved.TLSCAFile)
}

func TestResolveEtcd_NormalizesTLSFiles(t *testing.T) {
	resolved, err := ResolveEtcd(Etcd{
		Endpoints:   []string{"https://etcd.corbie-production.svc.cluster.local:2379"},
		TLSCAFile:   "  /etc/etcd/ca.crt  ",
		TLSCertFile: "  /etc/etcd/tls.crt  ",
		TLSKeyFile:  "  /etc/etcd/tls.key  ",
	})
	require.NoError(t, err)
	assert.Equal(t, "/etc/etcd/ca.crt", resolved.TLSCAFile)
	assert.Equal(t, "/etc/etcd/tls.crt", resolved.TLSCertFile)
	assert.Equal(t, "/etc/etcd/tls.key", resolved.TLSKeyFile)

	// A CA alone is valid: server authentication without a client certificate.
	caOnly, err := ResolveEtcd(Etcd{
		Endpoints: []string{"https://etcd.corbie-production.svc.cluster.local:2379"},
		TLSCAFile: "/etc/etcd/ca.crt",
	})
	require.NoError(t, err)
	assert.Empty(t, caOnly.TLSCertFile)
}

func TestResolveEtcd_RequiresBothCertAndKey(t *testing.T) {
	_, err := ResolveEtcd(Etcd{
		Endpoints:   []string{"https://etcd.corbie-production.svc.cluster.local:2379"},
		TLSCertFile: "/etc/etcd/tls.crt",
	})
	require.Error(t, err)
	assert.ErrorContains(t, err, "etcd.tls_cert_file and etcd.tls_key_file must both be set")
}

func TestResolveEtcd_RequiresEndpoints(t *testing.T) {
	_, err := ResolveEtcd(Etcd{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "etcd.endpoints")
}
