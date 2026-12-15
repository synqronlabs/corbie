// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"context"
	"unicode/utf8"

	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// Config is a relay's endpoint and username as the client wrote them, and the length of its
// password. It is what the API returns; the edge agents connect with the secret in OpenBao, whose
// host is trimmed.
type Config struct {
	Host           string
	Port           int
	Username       string
	PasswordLength int
}

// configOf is the configuration a create or an update stores, from the values as written.
func configOf(host string, port int, username, password string) Config {
	return Config{Host: host, Port: port, Username: username, PasswordLength: utf8.RuneCountInString(password)}
}

// storedConfig is the configuration the row keeps, and false for a row created before relays kept
// it, or whose credentials an older image replaced without it, until the scheduler's backfill
// fills it.
func storedConfig(row db.SmtpRelay) (Config, bool) {
	if row.Host == nil || row.Port == nil || row.Username == nil || row.PasswordLength == nil ||
		row.ConfigVaultPath == nil || *row.ConfigVaultPath != row.VaultPath {
		return Config{}, false
	}
	return Config{
		Host: *row.Host, Port: int(*row.Port), Username: *row.Username, PasswordLength: int(*row.PasswordLength),
	}, true
}

// configFromSecret is the configuration of a relay that has none in its row: what OpenBao holds,
// which is the trimmed form.
func configFromSecret(secret secrets.SMTPRelaySecret) Config {
	return configOf(secret.Host, secret.Port, secret.Username, secret.Password)
}

// Config returns the relay's configuration: from its row, or from OpenBao for a row the backfill
// has not reached yet. It reports false when the configuration cannot be read now, so one relay
// never fails a read or a change that has already committed: a relay whose credentials were never
// stored has nothing in OpenBao to read, and a failed read is logged.
func (s *Service) Config(ctx context.Context, row db.SmtpRelay) (Config, bool) {
	if config, ok := storedConfig(row); ok {
		return config, true
	}
	if !row.SecretPresent {
		return Config{}, false
	}
	secret, err := s.secrets.GetSMTPRelay(ctx, row.TenantID, row.VaultPath)
	if err != nil {
		s.log(ctx).WarnContext(ctx, "read relay configuration failed; returning the relay without it", "tenant_id", row.TenantID, "relay_id", row.ID, "err", err)
		return Config{}, false
	}
	return configFromSecret(secret), true
}
