// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relay

import (
	"errors"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	"corbie.sh/secrets"
)

// The constraints relay writes tell apart. The deactivation and delete triggers raise
// tenant_resource_referenced for a relay a published routing script still names.
const (
	constraintRefUnique  = "smtp_relays_tenant_id_relay_ref_key"
	constraintReferenced = "tenant_resource_referenced"
)

// connection is a checked relay endpoint: the display name, the secret the edge agents connect
// with, and the configuration as the client wrote it.
type connection struct {
	displayName string
	secret      secrets.SMTPRelaySecret
	config      Config
}

// normalizeConnection checks a relay's endpoint and credentials. The secret's host is trimmed; the
// configuration keeps every value as given, so a read returns what the client wrote. The
// credentials are kept exactly as given in both: a username or a password may legitimately begin
// or end with a space.
func normalizeConnection(displayName, host string, port int, username, password string) (connection, error) {
	name, err := api.DisplayName(displayName)
	if err != nil {
		return connection{}, err
	}
	trimmedHost := strings.TrimSpace(host)
	switch {
	case trimmedHost == "":
		return connection{}, invalidField("/host", "required", "host is required")
	case port < 1 || port > 65535:
		return connection{}, invalidField("/port", "invalid", "port must be between 1 and 65535")
	case strings.TrimSpace(username) == "":
		return connection{}, invalidField("/username", "required", "username is required")
	case strings.TrimSpace(password) == "":
		return connection{}, invalidField("/password", "required", "password is required")
	}
	return connection{
		displayName: name,
		secret:      secrets.SMTPRelaySecret{Host: trimmedHost, Port: port, Username: username, Password: password},
		config:      configOf(host, port, username, password),
	}, nil
}

func invalidField(pointer, code, detail string) error {
	return api.Invalid(detail, api.FieldError{Pointer: pointer, Code: code, Detail: detail})
}

// isConstraint reports whether err is the named constraint's violation. It is how the store's
// checks reach this package as domain errors.
func isConstraint(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}
