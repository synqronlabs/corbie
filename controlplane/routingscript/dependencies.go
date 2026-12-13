// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/mail/mailaddr"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

const (
	statusVerified            = "verified"
	autoReplyTemplateMaxBytes = 1 << 20
)

// validationError is an author's problem with one dependency: an unknown, inactive, unverified,
// or unleased resource. policy.ErrResourceInvalid wraps it so the validator reports a diagnostic
// instead of failing the save.
type validationError struct {
	message string
}

// Error implements the error interface and reports the operation failure.
func (e validationError) Error() string { return e.message }

func newValidationError(format string, args ...any) error {
	return validationError{message: fmt.Sprintf(format, args...)}
}

// resolverQueries are the tenant-scoped lookups a dependency resolution makes.
type resolverQueries interface {
	GetDedicatedIPLeaseByRef(ctx context.Context, arg db.GetDedicatedIPLeaseByRefParams) (db.GetDedicatedIPLeaseByRefRow, error)
	GetSMTPRelayByRef(ctx context.Context, arg db.GetSMTPRelayByRefParams) (db.SmtpRelay, error)
	GetStorageIntegrationByRef(ctx context.Context, arg db.GetStorageIntegrationByRefParams) (db.StorageIntegration, error)
	GetWebhookEndpointByRef(ctx context.Context, arg db.GetWebhookEndpointByRefParams) (db.WebhookEndpoint, error)
	GetAutoReplyTemplateByRef(ctx context.Context, arg db.GetAutoReplyTemplateByRefParams) (db.AutoReplyTemplate, error)
	GetSMTPForwardDestinationByRef(ctx context.Context, arg db.GetSMTPForwardDestinationByRefParams) (db.SmtpForwardDestination, error)
	GetRecipientSetByRef(ctx context.Context, arg db.GetRecipientSetByRefParams) (db.RecipientSet, error)
	GetDomainByName(ctx context.Context, arg db.GetDomainByNameParams) (db.Domain, error)
}

// scriptResolver resolves a routing script's deps manifest for one workspace listener. Every
// lookup is tenant-scoped and applies the check the matching effect carries, so the manifest is a
// property of the saved revision.
type scriptResolver struct {
	queries  resolverQueries
	tenantID uuid.UUID
	listener db.Listener
}

// Resolve implements policy.Resolver.
func (r scriptResolver) Resolve(ctx context.Context, kind policy.DepKind, name string) (string, error) {
	var err error
	switch kind {
	case policy.DepForward:
		err = validateForwardDestinationRef(ctx, r.queries, r.tenantID, name)
	case policy.DepRelay:
		err = validateRelayRef(ctx, r.queries, r.tenantID, name)
	case policy.DepStorage:
		err = validateStorageRef(ctx, r.queries, r.tenantID, name)
	case policy.DepEndpoint:
		err = validateEndpointRef(ctx, r.queries, r.tenantID, name)
	case policy.DepTemplate:
		err = validateTemplateRef(ctx, r.queries, r.tenantID, name)
	case policy.DepPool:
		poolID, resolveErr := validatePoolRef(ctx, r.queries, r.tenantID, r.listener.StreamType, name)
		if resolveErr != nil {
			return "", asResourceInvalid(resolveErr)
		}
		return poolID, nil
	case policy.DepSets:
		err = validateRecipientSetRef(ctx, r.queries, r.tenantID, name)
	default:
		err = newValidationError("unknown dependency kind %q", kind)
	}
	if err != nil {
		return "", asResourceInvalid(err)
	}
	return name, nil
}

// asResourceInvalid marks an author's problem as one the validator reports, and leaves any other
// error as the infrastructure failure it is.
func asResourceInvalid(err error) error {
	var invalid validationError
	if errors.As(err, &invalid) {
		return fmt.Errorf("%w: %s", policy.ErrResourceInvalid, invalid.message)
	}
	return err
}

// validatePoolRef resolves a deps.pool name to a dedicated pool the workspace leases, which must
// be active and match the listener's stream type. The runtime lease check stays authoritative;
// this is the save-time check.
func validatePoolRef(ctx context.Context, q resolverQueries, tenantID uuid.UUID, streamType, ref string) (string, error) {
	lease, err := q.GetDedicatedIPLeaseByRef(ctx, db.GetDedicatedIPLeaseByRefParams{TenantID: tenantID, Ref: ref})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", newValidationError("pool %q is not an active dedicated pool leased to this tenant", ref)
		}
		return "", err
	}
	if !strings.EqualFold(strings.TrimSpace(lease.StreamType), strings.TrimSpace(streamType)) {
		return "", newValidationError("pool %q stream type %s does not match the listener stream type %s", ref, lease.StreamType, streamType)
	}
	return lease.PoolID.String(), nil
}

func validateRelayRef(ctx context.Context, q resolverQueries, tenantID uuid.UUID, ref string) error {
	if ref == "" {
		return newValidationError("relay_ref is required")
	}
	relay, err := q.GetSMTPRelayByRef(ctx, db.GetSMTPRelayByRefParams{TenantID: tenantID, RelayRef: ref})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return newValidationError("relay %q does not exist for this tenant", ref)
		}
		return err
	}
	if relay.IsActive != nil && !*relay.IsActive {
		return newValidationError("relay %q is inactive", ref)
	}
	return nil
}

func validateStorageRef(ctx context.Context, q resolverQueries, tenantID uuid.UUID, ref string) error {
	if ref == "" {
		return newValidationError("storage_ref is required")
	}
	storage, err := q.GetStorageIntegrationByRef(ctx, db.GetStorageIntegrationByRefParams{TenantID: tenantID, StorageRef: ref})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return newValidationError("storage integration %q does not exist for this tenant", ref)
		}
		return err
	}
	if storage.IsActive != nil && !*storage.IsActive {
		return newValidationError("storage integration %q is inactive", ref)
	}
	return nil
}

func validateEndpointRef(ctx context.Context, q resolverQueries, tenantID uuid.UUID, ref string) error {
	if ref == "" {
		return newValidationError("webhook_ref is required")
	}
	endpoint, err := q.GetWebhookEndpointByRef(ctx, db.GetWebhookEndpointByRefParams{TenantID: tenantID, WebhookRef: ref})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return newValidationError("endpoint %q does not exist for this tenant", ref)
		}
		return err
	}
	if !endpoint.IsActive {
		return newValidationError("endpoint %q is inactive", ref)
	}
	return nil
}

func validateForwardDestinationRef(ctx context.Context, q resolverQueries, tenantID uuid.UUID, ref string) error {
	destination, err := q.GetSMTPForwardDestinationByRef(ctx, db.GetSMTPForwardDestinationByRefParams{
		TenantID: tenantID, DestinationRef: ref,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return newValidationError("forward destination %q does not exist for this tenant", ref)
		}
		return fmt.Errorf("load SMTP forward destination %q: %w", ref, err)
	}
	if destination.VerificationStatus != statusVerified {
		return newValidationError("forward destination %q is not verified", ref)
	}
	return nil
}

func validateTemplateRef(ctx context.Context, q resolverQueries, tenantID uuid.UUID, ref string) error {
	if ref == "" {
		return newValidationError("template_ref is required")
	}
	template, err := q.GetAutoReplyTemplateByRef(ctx, db.GetAutoReplyTemplateByRefParams{TenantID: tenantID, TemplateRef: ref})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return newValidationError("auto-reply template %q does not exist for this tenant", ref)
		}
		return err
	}
	if template.IsActive != nil && !*template.IsActive {
		return newValidationError("auto-reply template %q is inactive", ref)
	}
	if err := validateTemplateSize(template); err != nil {
		return err
	}
	return validateTemplateFromAddress(ctx, q, tenantID, template.FromAddress)
}

// validateTemplateSize refuses a template whose rendered parts exceed the mail-path limit.
func validateTemplateSize(template db.AutoReplyTemplate) error {
	size := len(template.FromAddress) + len(template.Subject) + len(template.Headers)
	if template.TextBody != nil {
		size += len(*template.TextBody)
	}
	if template.HtmlBody != nil {
		size += len(*template.HtmlBody)
	}
	if size > autoReplyTemplateMaxBytes {
		return newValidationError("auto reply template %q exceeds the 1 MiB size limit", template.TemplateRef)
	}
	return nil
}

// validateTemplateFromAddress requires the template's sender to be a mailbox on a verified,
// DKIM-signed sending domain of the workspace, which is what makes the reply sendable.
func validateTemplateFromAddress(ctx context.Context, q resolverQueries, tenantID uuid.UUID, rawAddress string) error {
	trimmed := strings.TrimSpace(rawAddress)
	if trimmed == "" {
		return newValidationError("auto reply from_address is empty")
	}
	mailbox, err := mailaddr.ParseMailbox(trimmed)
	if err != nil {
		return newValidationError("parse auto reply from_address %q: %v", trimmed, err)
	}
	if err := resolveSendingDomain(ctx, q, tenantID, mailbox.Domain); err != nil {
		return err
	}
	if strings.TrimSpace(mailbox.String()) == "" {
		return newValidationError("auto reply from_address %q resolves to an empty mailbox", trimmed)
	}
	return nil
}

// resolveSendingDomain checks that the workspace owns the exact sending domain and that it is
// verified and DKIM-signed.
func resolveSendingDomain(ctx context.Context, q resolverQueries, tenantID uuid.UUID, domain string) error {
	normalized := normalizeSendingDomain(domain)
	if normalized == "" {
		return newValidationError("address domain is empty")
	}
	resolved, err := q.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: normalized})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return newValidationError("tenant does not own exact sending domain %q", normalized)
		}
		return err
	}
	if resolved.Status == nil || !strings.EqualFold(strings.TrimSpace(*resolved.Status), statusVerified) {
		return newValidationError("tenant sending domain %q is not verified", normalized)
	}
	if resolved.DkimVerified == nil || !*resolved.DkimVerified {
		return newValidationError("tenant sending domain %q is not DKIM verified", normalized)
	}
	return nil
}

func normalizeSendingDomain(domain string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
}

func validateRecipientSetRef(ctx context.Context, q resolverQueries, tenantID uuid.UUID, ref string) error {
	if _, err := q.GetRecipientSetByRef(ctx, db.GetRecipientSetByRefParams{TenantID: tenantID, SetRef: ref}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return newValidationError("recipient set %q does not exist for this tenant", ref)
		}
		return err
	}
	return nil
}
