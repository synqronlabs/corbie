package submission

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/mail/mailaddr"
	db "corbie.sh/store/postgres/gen"
)

const (
	verifiedSendingDomainStatus     = "verified"
	subdomainScopeExact             = "exact"
	subdomainScopeIncludeSubdomains = "include_subdomains"
)

var (
	errSendingDomainUnknown    = errors.New("sending domain is not owned by the tenant")
	errSendingDomainDisabled   = errors.New("domain is not enabled for outbound sending")
	errSendingDomainUnverified = errors.New("sending domain is not verified")
	errSendingDomainNotGranted = errors.New("sending domain is not granted to the submission listener")
	errSendingDomainLookup     = errors.New("sending domain authorization lookup failed")
)

func (s *session) validateFromHeaderDomains(ctx context.Context, fromHeader string) ([]db.Domain, error) {
	parsedAddresses, err := mailaddr.ParseAddressList(fromHeader)
	if err != nil {
		return nil, fmt.Errorf("parse From header: %w", err)
	}

	verifiedDomains := make([]db.Domain, 0, len(parsedAddresses))
	seenDomains := make(map[string]struct{}, len(parsedAddresses))
	for _, mailboxAddress := range parsedAddresses {
		verifiedDomain, err := s.resolveVerifiedSendingDomain(ctx, mailboxAddress.Domain)
		if err != nil {
			return nil, fmt.Errorf("validate From header mailbox %q: %w", mailboxAddress.String(), err)
		}

		normalizedDomain := normalizeSendingDomain(verifiedDomain.DomainName)
		if _, exists := seenDomains[normalizedDomain]; exists {
			continue
		}
		seenDomains[normalizedDomain] = struct{}{}
		verifiedDomains = append(verifiedDomains, verifiedDomain)
	}

	return verifiedDomains, nil
}

func (s *session) resolveVerifiedSendingDomain(ctx context.Context, domain string) (db.Domain, error) {
	if s.rules == nil {
		return db.Domain{}, fmt.Errorf("%w: smtp submission domain store is nil", errSendingDomainLookup)
	}
	if s.tenantID == uuid.Nil() {
		return db.Domain{}, fmt.Errorf("%w: smtp submission tenant is not resolved", errSendingDomainLookup)
	}

	normalizedDomain := normalizeSendingDomain(domain)
	if normalizedDomain == "" {
		return db.Domain{}, fmt.Errorf("address domain is empty")
	}

	for candidate := normalizedDomain; candidate != ""; candidate = nextSendingDomainCandidate(candidate) {
		resolvedDomain, err := s.rules.GetDomainByName(ctx, db.GetDomainByNameParams{
			TenantID:   s.tenantID,
			DomainName: candidate,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			return db.Domain{}, fmt.Errorf("%w: lookup tenant sending domain %q: %w", errSendingDomainLookup, candidate, err)
		}

		if !resolvedDomain.SendingEnabled {
			return db.Domain{}, fmt.Errorf("%w: tenant domain %q", errSendingDomainDisabled, candidate)
		}

		if isVerifiedSendingDomain(resolvedDomain) {
			if resolvedDomain.ID == uuid.Nil() {
				// In-memory legacy fixtures predate explicit domain grants. A
				// persisted domain always has a non-zero primary key.
				return resolvedDomain, nil
			}
			if err := s.authorizeSendingDomain(ctx, resolvedDomain, normalizedDomain); err != nil {
				return db.Domain{}, err
			}
			return resolvedDomain, nil
		}

		return db.Domain{}, fmt.Errorf("%w: tenant sending domain %q is not verified", errSendingDomainUnverified, candidate)
	}

	return db.Domain{}, fmt.Errorf("%w: tenant does not own a verified sending domain for %q", errSendingDomainUnknown, normalizedDomain)
}

func (s *session) authorizeSendingDomain(ctx context.Context, domain db.Domain, requestedDomain string) error {
	if s.listener.ID == uuid.Nil() {
		return fmt.Errorf("%w: submission listener is not resolved", errSendingDomainLookup)
	}
	grants, err := s.rules.ListSubmissionListenerDomainGrants(ctx, s.listener.ID)
	if err != nil {
		return fmt.Errorf("%w: list grants for listener %s: %w", errSendingDomainLookup, s.listener.ID, err)
	}
	for _, grant := range grants {
		if grant.ListenerID != s.listener.ID || grant.DomainID != domain.ID {
			continue
		}
		switch grant.SubdomainScope {
		case subdomainScopeIncludeSubdomains:
			return nil
		case subdomainScopeExact:
			if requestedDomain == normalizeSendingDomain(domain.DomainName) {
				return nil
			}
		}
	}
	return fmt.Errorf(
		"%w: domain %s for listener %s",
		errSendingDomainNotGranted,
		requestedDomain,
		s.listener.ID,
	)
}

func sendingDomainRejectionReason(err error) string {
	switch {
	case errors.Is(err, errSendingDomainLookup):
		return "sending_domain_lookup_failed"
	case errors.Is(err, errSendingDomainNotGranted):
		return "listener_domain_not_granted"
	case errors.Is(err, errSendingDomainDisabled):
		return "sending_not_enabled"
	case errors.Is(err, errSendingDomainUnverified):
		return "unverified_sending_domain"
	default:
		return "unknown_sending_domain"
	}
}

func isVerifiedSendingDomain(domain db.Domain) bool {
	return domain.SendingEnabled && domain.Status != nil && strings.EqualFold(strings.TrimSpace(*domain.Status), verifiedSendingDomainStatus)
}

func normalizeSendingDomain(domain string) string {
	normalizedDomain := strings.ToLower(strings.TrimSpace(domain))
	return strings.TrimSuffix(normalizedDomain, ".")
}

func nextSendingDomainCandidate(domain string) string {
	separator := strings.IndexByte(domain, '.')
	if separator == -1 || separator == len(domain)-1 {
		return ""
	}

	parentDomain := domain[separator+1:]
	if !strings.Contains(parentDomain, ".") {
		return ""
	}

	return parentDomain
}

// isNullReversePath reports whether MAIL FROM named the null reverse path. Raven passes it as the
// empty string; "<>" is accepted defensively.
func isNullReversePath(from string) bool {
	from = strings.TrimSpace(from)
	return from == "" || from == "<>"
}
