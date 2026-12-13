// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package inboundroute

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	"corbie.sh/dnsname"
)

// The unique constraints inbound-route writes tell apart.
const (
	constraintRouteDomainUnique    = "inbound_routes_domain_name_key"
	constraintDomainGloballyUnique = "domains_domain_name_global_unique"
)

// normalizeDomainName lowercases a public DNS name and drops its trailing dot, as the domain
// resource does, so a route's name is the same string the workspace's domain is stored under.
func normalizeDomainName(name string) (string, error) {
	normalized, err := dnsname.Normalize("domain_name", name)
	if err != nil {
		var invalid *dnsname.Error
		if errors.As(err, &invalid) {
			return "", api.Invalid(invalid.Detail, api.FieldError{Pointer: "/domain_name", Code: "invalid", Detail: invalid.Detail})
		}
		return "", err
	}
	return normalized, nil
}

// uniqueOn reports whether err violates the named unique constraint.
func uniqueOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return api.IsUniqueViolation(err) && errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}
