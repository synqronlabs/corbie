package domain

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	"corbie.sh/dnsname"
	"corbie.sh/mail/mailaddr"
)

// The scopes a sending-domain grant covers.
const (
	scopeExact             = "exact"
	scopeIncludeSubdomains = "include_subdomains"
)

// The unique constraints domain creation tells apart.
const (
	constraintTokenUnique        = "domains_verification_token_key" //nolint:gosec // G101: a constraint name, not a credential.
	constraintNameGloballyUnique = "domains_domain_name_global_unique"
	constraintNameUniquePerOwner = "domains_tenant_id_domain_name_key"
)

// Grant is one domain a submission listener may send from.
type Grant struct {
	DomainID       uuid.UUID
	SubdomainScope string
}

// normalizeDomainName lowercases a public DNS name and drops its trailing dot.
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

// normalizeDMARCReportAddress checks that a DMARC report address is a bare mailbox at the domain
// itself and lowercases its domain. A blank address is unset (nil).
func normalizeDMARCReportAddress(value, domainName string) (*string, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil, nil
	}
	parsed, err := mailaddr.ParseMailbox(value)
	if err != nil || !strings.EqualFold(parsed.String(), value) {
		return nil, invalidReportAddress("dmarc_report_address must be a valid email address")
	}
	if !strings.EqualFold(parsed.Domain, domainName) {
		return nil, invalidReportAddress("dmarc_report_address must use the onboarded domain " + domainName)
	}
	// String applies the RFC 5321 quoting a stored local part may need, so a quoted local part
	// survives normalization instead of losing its quotes.
	parsed.Domain = strings.ToLower(parsed.Domain)
	normalized := parsed.String()
	return &normalized, nil
}

func invalidReportAddress(detail string) error {
	return api.Invalid(detail, api.FieldError{Pointer: "/dmarc_report_address", Code: "invalid", Detail: detail})
}

// normalizeGrants checks a sending-domain policy's grants: each names a domain once, and its scope
// is exact (the default) or include_subdomains. They are returned in domain ID order.
func normalizeGrants(requests []Grant) ([]Grant, error) {
	grants := make([]Grant, 0, len(requests))
	seen := make(map[uuid.UUID]struct{}, len(requests))
	for i, request := range requests {
		pointer := fmt.Sprintf("/grants/%d", i)
		if request.DomainID == uuid.Nil {
			return nil, invalidGrant(pointer+"/domain_id", fmt.Sprintf("grants[%d].domain_id must be a valid UUID", i))
		}
		if _, repeated := seen[request.DomainID]; repeated {
			return nil, invalidGrant(pointer+"/domain_id", fmt.Sprintf("grants[%d].domain_id must not be repeated", i))
		}
		seen[request.DomainID] = struct{}{}
		scope := strings.ToLower(strings.TrimSpace(request.SubdomainScope))
		if scope == "" {
			scope = scopeExact
		}
		if scope != scopeExact && scope != scopeIncludeSubdomains {
			return nil, invalidGrant(pointer+"/subdomain_scope", fmt.Sprintf("grants[%d].subdomain_scope must be 'exact' or 'include_subdomains'", i))
		}
		grants = append(grants, Grant{DomainID: request.DomainID, SubdomainScope: scope})
	}
	slices.SortFunc(grants, func(a, b Grant) int { return strings.Compare(a.DomainID.String(), b.DomainID.String()) })
	return grants, nil
}

func invalidGrant(pointer, detail string) error {
	return api.Invalid(detail, api.FieldError{Pointer: pointer, Code: "invalid", Detail: detail})
}

// uniqueOn reports whether err violates the named unique constraint.
func uniqueOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return api.IsUniqueViolation(err) && errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}
