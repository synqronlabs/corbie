// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package etcd

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNew_RequiresEndpoint(t *testing.T) {
	_, err := New(Config{})
	require.Error(t, err)
	assert.ErrorContains(t, err, "endpoints")
}

func TestNormalizeConfig_TrimsEndpointsAndDefaultsTimeout(t *testing.T) {
	cfg := normalizeConfig(Config{
		Endpoints: []string{"  http://localhost:2379  ", "", "  http://localhost:2381"},
		Username:  " dev ",
		Password:  " secret ",
	})

	assert.Equal(t, []string{"http://localhost:2379", "http://localhost:2381"}, cfg.Endpoints)
	assert.Equal(t, "dev", cfg.Username)
	assert.Equal(t, "secret", cfg.Password)
	assert.Equal(t, 5*time.Second, cfg.DialTimeout)
}

func TestNormalizeConfig_NormalizesHealthPrefixToADirectory(t *testing.T) {
	// A role is granted on /skydns/, and etcd refuses a request whose range is
	// not entirely inside a granted range, so a bare /skydns would be denied.
	for _, tc := range []struct{ in, want string }{
		{in: "/skydns", want: "/skydns/"},
		{in: "/skydns/", want: "/skydns/"},
		{in: "skydns", want: "/skydns/"},
		{in: "  /skydns  ", want: "/skydns/"},
		{in: "", want: ""},
	} {
		cfg := normalizeConfig(Config{
			Endpoints:    []string{"http://localhost:2379"},
			HealthPrefix: tc.in,
		})
		assert.Equal(t, tc.want, cfg.HealthPrefix, "input %q", tc.in)
	}
}

func TestLoadTLSConfig_RequiresCertAndKeyTogether(t *testing.T) {
	_, err := loadTLSConfig(TLSConfig{CertFile: "client.crt"})
	require.Error(t, err)
	assert.ErrorContains(t, err, "both TLS cert and key")
}
