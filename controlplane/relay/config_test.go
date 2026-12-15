// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"

	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// storedRelayRow is a relay whose row keeps the configuration written with configPath.
func storedRelayRow(path, configPath string) db.SmtpRelay {
	row := relayRow(uuid.New(), uuid.New(), path)
	host, port, username, length := " smtp.provider.example", int32(2525), "user", int32(9)
	row.Host, row.Port, row.Username, row.PasswordLength = &host, &port, &username, &length
	row.ConfigVaultPath = &configPath
	return row
}

// TestConfigReadsTheRowWithoutOpenBao is the list path: a row that keeps its configuration is
// answered from Postgres alone.
func TestConfigReadsTheRowWithoutOpenBao(t *testing.T) {
	fake := &fakeSecrets{}
	path := "tenants/t/resources/smtp-relays/r/versions/v"

	config, ok := newTestService(t, newMockQuerier(t), fake).Config(t.Context(), storedRelayRow(path, path))

	assert.True(t, ok)
	assert.Equal(t, Config{Host: " smtp.provider.example", Port: 2525, Username: "user", PasswordLength: 9}, config)
	assert.Empty(t, fake.reads, "a stored configuration never reaches OpenBao")
}

// TestConfigFallsBackToOpenBaoBeforeTheBackfill covers a relay created before rows kept their
// configuration: it is read from the version the row points at.
func TestConfigFallsBackToOpenBaoBeforeTheBackfill(t *testing.T) {
	fake := &fakeSecrets{stored: secrets.SMTPRelaySecret{Host: "smtp.provider.example", Port: 587, Username: "user", Password: "pässword"}}
	row := relayRow(uuid.New(), uuid.New(), "tenants/t/resources/smtp-relays/r/versions/v#v=3")

	config, ok := newTestService(t, newMockQuerier(t), fake).Config(t.Context(), row)

	assert.True(t, ok)
	assert.Equal(t, Config{Host: "smtp.provider.example", Port: 587, Username: "user", PasswordLength: 8}, config)
	assert.Equal(t, []string{row.VaultPath}, fake.reads)
}

// TestConfigIgnoresConfigurationOfReplacedCredentials covers an older image moving the row to new
// credentials without writing their configuration: the stale columns are not returned.
func TestConfigIgnoresConfigurationOfReplacedCredentials(t *testing.T) {
	fake := &fakeSecrets{stored: secrets.SMTPRelaySecret{Host: "new.provider.example", Port: 587, Username: "new", Password: "secret"}}
	row := storedRelayRow("relay#v=4", "relay#v=3")

	config, ok := newTestService(t, newMockQuerier(t), fake).Config(t.Context(), row)

	assert.True(t, ok)
	assert.Equal(t, Config{Host: "new.provider.example", Port: 587, Username: "new", PasswordLength: 6}, config)
	assert.Equal(t, []string{"relay#v=4"}, fake.reads)
}

// TestConfigIsUnavailableWithoutCredentials covers a row whose credentials were never stored: it
// has nothing in OpenBao, so nothing is read and the relay is returned without configuration.
func TestConfigIsUnavailableWithoutCredentials(t *testing.T) {
	fake := &fakeSecrets{getErr: assert.AnError}
	row := relayRow(uuid.New(), uuid.New(), "staged")
	row.SecretPresent = false

	_, ok := newTestService(t, newMockQuerier(t), fake).Config(t.Context(), row)

	assert.False(t, ok)
	assert.Empty(t, fake.reads)
}

func TestConfigIsUnavailableWhenTheSecretCannotBeRead(t *testing.T) {
	fake := &fakeSecrets{getErr: assert.AnError}

	_, ok := newTestService(t, newMockQuerier(t), fake).Config(t.Context(), relayRow(uuid.New(), uuid.New(), "p"))

	assert.False(t, ok)
}
