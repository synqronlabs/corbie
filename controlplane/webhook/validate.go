// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"errors"
	"net/netip"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	"corbie.sh/httpguard"
)

// constraintReferenced is the trigger that refuses deactivating or deleting a resource a published
// routing script still names.
const constraintReferenced = "tenant_resource_referenced"

// constraintNotificationWebhook is the foreign key from a listener's notification setting to the
// endpoint its events are delivered to.
const constraintNotificationWebhook = "listeners_notification_webhook_fkey"

// foreignKeyViolation is Postgres's SQLSTATE for a foreign key violation, which the reference
// triggers raise.
const foreignKeyViolation = "23503"

// normalizeTargetURL accepts only an absolute https URL whose host is a public destination, and
// returns it as it will be stored.
func (s *Service) normalizeTargetURL(ctx context.Context, value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", invalidTarget("target_url is required")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", invalidTarget("target_url is not a valid URL")
	}
	if parsed.Scheme != "https" {
		return "", invalidTarget("target_url must use https")
	}
	if parsed.Host == "" {
		return "", invalidTarget("target_url host is required")
	}
	if err := s.checkPublicDestination(ctx, parsed.Hostname()); err != nil {
		return "", err
	}
	return parsed.String(), nil
}

// checkPublicDestination refuses a host that is, or resolves to, a non-public address. A host that
// does not resolve is accepted: the routing call path resolves again and refuses non-public
// addresses on every dial, so a stored URL cannot reach the platform's own network either way.
func (s *Service) checkPublicDestination(ctx context.Context, host string) error {
	if host == "" {
		return invalidTarget("target_url host is required")
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return s.validateDestinationAddr(addr)
	}
	addrs, err := s.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil
	}
	for _, addr := range addrs {
		if err := s.validateDestinationAddr(addr); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) validateDestinationAddr(addr netip.Addr) error {
	if err := httpguard.ValidatePublicDestinationAddr(addr, nil, s.allowPrivate, "webhook endpoint"); err != nil {
		return invalidTarget("target_url must not address a non-public destination")
	}
	return nil
}

// invalidTarget is a target_url the contract's schema accepts but the platform will not call.
func invalidTarget(detail string) error {
	return api.Invalid(detail, api.FieldError{Pointer: "/target_url", Code: "invalid", Detail: detail})
}

// isReferenced reports whether err is the refusal to deactivate or delete an endpoint that a
// published routing script names or a listener delivers its notifications to.
func isReferenced(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == foreignKeyViolation &&
		(pgErr.ConstraintName == constraintReferenced || pgErr.ConstraintName == constraintNotificationWebhook)
}
