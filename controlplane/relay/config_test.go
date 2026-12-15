// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/secrets"
)

// TestConfigReadsTheRowWithoutOpenBao is the list path: a row that keeps its configuration is
// answered from Postgres alone.
func TestConfigReadsTheRowWithoutOpenBao(t *testing.T) {
	fake := &fakeSecrets{}
	row := relayRow(uuid.New(), uuid.New(), "tenants/t/resources/smtp-relays/r/versions/v")
	host, port, username, length := " smtp.provider.example", int32(2525), "user", int32(9)
	row.Host, row.Port, row.Username, row.PasswordLength = &host, &port, &username, &length

	config, err := newTestService(t, newMockQuerier(t), fake).Config(t.Context(), row)

	require.NoError(t, err)
	assert.Equal(t, Config{Host: " smtp.provider.example", Port: 2525, Username: "user", PasswordLength: 9}, config)
	assert.Empty(t, fake.reads, "a stored configuration never reaches OpenBao")
}

// TestConfigFallsBackToOpenBaoBeforeTheBackfill covers a relay created before rows kept their
// configuration: it is read from the version the row points at.
func TestConfigFallsBackToOpenBaoBeforeTheBackfill(t *testing.T) {
	fake := &fakeSecrets{stored: secrets.SMTPRelaySecret{Host: "smtp.provider.example", Port: 587, Username: "user", Password: "pässword"}}
	row := relayRow(uuid.New(), uuid.New(), "tenants/t/resources/smtp-relays/r/versions/v#v=3")

	config, err := newTestService(t, newMockQuerier(t), fake).Config(t.Context(), row)

	require.NoError(t, err)
	assert.Equal(t, Config{Host: "smtp.provider.example", Port: 587, Username: "user", PasswordLength: 8}, config)
	assert.Equal(t, []string{row.VaultPath}, fake.reads)
}

func TestConfigReportsAnUnreadableSecret(t *testing.T) {
	fake := &fakeSecrets{getErr: assert.AnError}

	_, err := newTestService(t, newMockQuerier(t), fake).Config(t.Context(), relayRow(uuid.New(), uuid.New(), "p"))

	assert.ErrorIs(t, err, assert.AnError)
}
