package inboundroute

import (
	"errors"
	"net"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
)

// The unique constraints inbound-route writes tell apart.
const (
	constraintRouteDomainUnique    = "inbound_routes_domain_name_key"
	constraintDomainGloballyUnique = "domains_domain_name_global_unique"
)

// normalizeDomainName lowercases a public DNS name and drops its trailing dot, as the domain
// resource does, so a route's name is the same string the workspace's domain is stored under.
func normalizeDomainName(name string) (string, error) {
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	switch {
	case name == "":
		return "", invalidName("domain_name is required")
	case name == "localhost":
		return "", invalidName("domain_name must be a public DNS name")
	case strings.Contains(name, "*"):
		return "", invalidName("domain_name must not be a wildcard")
	case len(name) > 253:
		return "", invalidName("domain_name must be 253 characters or fewer")
	case net.ParseIP(name) != nil:
		return "", invalidName("domain_name must not be an IP address")
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 {
		return "", invalidName("domain_name must contain at least two labels")
	}
	for _, label := range labels {
		if detail := labelProblem(label); detail != "" {
			return "", invalidName(detail)
		}
	}
	return name, nil
}

// labelProblem says what is wrong with one label of a domain name, or nothing.
func labelProblem(label string) string {
	if label == "" {
		return "domain_name must not contain empty labels"
	}
	if len(label) > 63 {
		return "domain_name labels must be 63 characters or fewer"
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return "domain_name labels must not start or end with '-'"
	}
	for _, r := range label {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return "domain_name labels may only contain letters, digits, and '-'"
		}
	}
	return ""
}

func invalidName(detail string) error {
	return api.Invalid(detail, api.FieldError{Pointer: "/domain_name", Code: "invalid", Detail: detail})
}

// uniqueOn reports whether err violates the named unique constraint.
func uniqueOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return api.IsUniqueViolation(err) && errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}
