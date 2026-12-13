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

// normalizeConnection checks a relay's endpoint and credentials, returning the relay's display
// name and the secret to store. The credentials are kept exactly as given: a username or a
// password may legitimately begin or end with a space.
func normalizeConnection(displayName, host string, port int, username, password string) (string, secrets.SMTPRelaySecret, error) {
	name, err := api.DisplayName(displayName)
	if err != nil {
		return "", secrets.SMTPRelaySecret{}, err
	}
	host = strings.TrimSpace(host)
	switch {
	case host == "":
		return "", secrets.SMTPRelaySecret{}, invalidField("/host", "required", "host is required")
	case port < 1 || port > 65535:
		return "", secrets.SMTPRelaySecret{}, invalidField("/port", "invalid", "port must be between 1 and 65535")
	case strings.TrimSpace(username) == "":
		return "", secrets.SMTPRelaySecret{}, invalidField("/username", "required", "username is required")
	case strings.TrimSpace(password) == "":
		return "", secrets.SMTPRelaySecret{}, invalidField("/password", "required", "password is required")
	}
	return name, secrets.SMTPRelaySecret{Host: host, Port: port, Username: username, Password: password}, nil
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
