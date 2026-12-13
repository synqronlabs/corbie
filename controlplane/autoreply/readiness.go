// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreply

import (
	"context"
	"errors"
	"strings"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/mail/mailaddr"
	db "corbie.sh/store/postgres/gen"
)

// verifiedSendingDomainStatus is the domain status a sending domain reaches when its DNS is
// verified.
const verifiedSendingDomainStatus = "verified"

// Status is why a template's sender address can or cannot send, in the contract's values.
type Status string

// The sender readiness states, in the contract's order of precedence.
const (
	StatusReady              Status = "ready"
	StatusInvalidFromAddress Status = "invalid_from_address"
	StatusDomainNotFound     Status = "domain_not_found"
	StatusSendingNotEnabled  Status = "sending_not_enabled"
	StatusDomainNotVerified  Status = "domain_not_verified"
	StatusDKIMNotVerified    Status = "dkim_not_verified"
)

// Readiness is whether a template's sender address can send now, and why not when it cannot.
type Readiness struct {
	Ready  bool
	Status Status
}

func newReadiness(status Status) Readiness {
	return Readiness{Ready: status == StatusReady, Status: status}
}

// readinessError is the domain error that refuses activating a template whose sender is not ready.
func readinessError(status Status) error {
	switch status {
	case StatusInvalidFromAddress:
		return ErrSenderInvalidFromAddress
	case StatusDomainNotFound:
		return ErrSenderDomainNotFound
	case StatusSendingNotEnabled:
		return ErrSenderSendingNotEnabled
	case StatusDomainNotVerified:
		return ErrSenderDomainNotVerified
	case StatusDKIMNotVerified:
		return ErrSenderDKIMNotVerified
	default:
		return ErrSenderNotReady
	}
}

// loadReadiness resolves one sender address against the workspace's sending domains.
func loadReadiness(ctx context.Context, store Store, tenantID uuid.UUID, fromAddress string) (Readiness, error) {
	domainName, ok := senderDomain(fromAddress)
	if !ok {
		return newReadiness(StatusInvalidFromAddress), nil
	}
	domain, err := store.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: domainName})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return newReadiness(StatusDomainNotFound), nil
	case err != nil:
		return Readiness{}, err
	}
	if !domain.SendingEnabled {
		return newReadiness(StatusSendingNotEnabled), nil
	}
	return readinessForDomain(domain.Status, domain.DkimVerified), nil
}

// readinessFromDomains resolves a sender address against a snapshot of the workspace's domains, so
// a list reads them once.
func readinessFromDomains(fromAddress string, domains map[string]db.ListDomainSendingReadinessByTenantRow) Readiness {
	domainName, ok := senderDomain(fromAddress)
	if !ok {
		return newReadiness(StatusInvalidFromAddress)
	}
	domain, found := domains[normalizeSendingDomain(domainName)]
	if !found {
		return newReadiness(StatusDomainNotFound)
	}
	if !domain.SendingEnabled {
		return newReadiness(StatusSendingNotEnabled)
	}
	return readinessForDomain(domain.Status, domain.DkimVerified)
}

// senderDomain is the normalized domain part of a mailbox, or false when the address is not one.
func senderDomain(fromAddress string) (string, bool) {
	parsed, err := mailaddr.ParseMailbox(fromAddress)
	if err != nil || strings.TrimSpace(parsed.Domain) == "" {
		return "", false
	}
	return normalizeSendingDomain(parsed.Domain), true
}

// readinessForDomain checks a sending domain's verification, requiring the exact domain, not a
// parent: a reply from a subdomain the workspace has not onboarded would not sign.
func readinessForDomain(status *string, dkimVerified *bool) Readiness {
	if status == nil || !strings.EqualFold(strings.TrimSpace(*status), verifiedSendingDomainStatus) {
		return newReadiness(StatusDomainNotVerified)
	}
	if dkimVerified == nil || !*dkimVerified {
		return newReadiness(StatusDKIMNotVerified)
	}
	return newReadiness(StatusReady)
}

// normalizeSendingDomain lowercases a domain name and drops its trailing dot.
func normalizeSendingDomain(domain string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
}
