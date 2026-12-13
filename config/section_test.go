// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// widgets stands in for a section another module owns, such as a cloud service's settings.
type widgets struct {
	Name     string        `koanf:"name"`
	Count    int           `koanf:"count"`
	Interval time.Duration `koanf:"interval"`
	Hosts    []string      `koanf:"hosts"`
}

func writeConfig(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	return path
}

func TestLoadSectionReadsFileOverlayAndDefaults(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	base := writeConfig(t, "config.yaml", `
env: staging
db:
  host: db.internal
widgets:
  count: 3
  hosts: [a, b]
`)
	t.Setenv("APP_CONFIG_OVERLAY_FILE", writeConfig(t, "overlay.yaml", `
widgets:
  hosts: [c]
`))

	var got widgets
	err := LoadSection(base, "widgets", map[string]any{"name": "default", "count": 1, "interval": "5s"}, &got)
	require.NoError(t, err)
	assert.Equal(t, widgets{Name: "default", Count: 3, Interval: 5 * time.Second, Hosts: []string{"c"}}, got)
}

func TestLoadIgnoresSectionsCoreDoesNotOwn(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	path := writeConfig(t, "config.yaml", "env: staging\nwidgets:\n  count: 3\n")
	_, err := Load(t.Context(), path)
	require.NoError(t, err)
}

func TestLoadSectionRejectsMisuse(t *testing.T) {
	t.Setenv("APP_ENV", "staging")
	path := writeConfig(t, "config.yaml", "env: staging\n")
	var w widgets
	cases := map[string]struct {
		key    string
		target any
	}{
		"empty key":       {"", &w},
		"nested key":      {"widgets.count", &w},
		"core section":    {"smtp_mta", &w},
		"core scalar key": {"env", &w},
		"non-pointer":     {"widgets", w},
		"nil target":      {"widgets", nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			require.Error(t, LoadSection(path, tc.key, nil, tc.target))
		})
	}
}
