// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package postgres

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
)

const testDSN = "postgres://user:pass@localhost:5432/app?sslmode=disable"

func TestConfigAppliesPoolSizing(t *testing.T) {
	poolConfig, err := Config(config.Database{
		DSN:             testDSN,
		MaxOpenConns:    10,
		MaxIdleConns:    5,
		ConnMaxLifetime: 300,
	})
	require.NoError(t, err)
	assert.EqualValues(t, 10, poolConfig.MaxConns)
	assert.EqualValues(t, 5, poolConfig.MinConns)
	assert.Equal(t, 300*time.Second, poolConfig.MaxConnLifetime)
}

// Service settings are authoritative: pool_* parameters in the DSN must not
// silently win over the documented configuration.
func TestConfigOverridesDSNPoolParameters(t *testing.T) {
	poolConfig, err := Config(config.Database{
		DSN:             testDSN + "&pool_max_conns=99&pool_min_conns=9&pool_max_conn_lifetime=1h",
		MaxOpenConns:    10,
		MaxIdleConns:    5,
		ConnMaxLifetime: 300,
	})
	require.NoError(t, err)
	assert.EqualValues(t, 10, poolConfig.MaxConns)
	assert.EqualValues(t, 5, poolConfig.MinConns)
	assert.Equal(t, 300*time.Second, poolConfig.MaxConnLifetime)
}

// A zero lifetime leaves pgxpool's default (one hour) in place.
func TestConfigLeavesDefaultLifetimeWhenUnset(t *testing.T) {
	poolConfig, err := Config(config.Database{
		DSN:          testDSN,
		MaxOpenConns: 10,
	})
	require.NoError(t, err)
	assert.Equal(t, time.Hour, poolConfig.MaxConnLifetime)
	assert.EqualValues(t, 0, poolConfig.MinConns)
}

func TestConfigRejectsInvalidSizing(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*config.Database)
	}{
		{name: "zero max conns", mutate: func(cfg *config.Database) { cfg.MaxOpenConns = 0 }},
		{name: "negative max conns", mutate: func(cfg *config.Database) { cfg.MaxOpenConns = -1 }},
		{name: "negative idle conns", mutate: func(cfg *config.Database) { cfg.MaxIdleConns = -1 }},
		{name: "idle conns exceed max conns", mutate: func(cfg *config.Database) { cfg.MaxIdleConns = 11 }},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.Database{DSN: testDSN, MaxOpenConns: 10, MaxIdleConns: 5, ConnMaxLifetime: 300}
			test.mutate(&cfg)
			_, err := Config(cfg)
			require.Error(t, err)
		})
	}
}

func TestConfigRejectsInvalidDSN(t *testing.T) {
	_, err := Config(config.Database{DSN: "://not-a-dsn", MaxOpenConns: 10, MaxIdleConns: 5})
	require.Error(t, err)
}
