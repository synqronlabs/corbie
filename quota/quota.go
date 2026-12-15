// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"uuid"

	db "corbie.sh/store/postgres/gen"
)

// Listener kinds that have their own workspace limit.
const (
	ListenerSubmission = "submission"
	ListenerMTA        = "mta"
)

// A Resource names one limit in the effective-quota row. The value is the limit's field name in the
// contract, so an over-limit response and a refused write name the same thing.
type Resource string

// The limits this library enforces.
const (
	SubmissionListeners             Resource = "max_submission_listeners"
	MTAListeners                    Resource = "max_mta_listeners"
	Domains                         Resource = "max_domains"
	InboundRoutes                   Resource = "max_inbound_routes"
	ListenerCredentials             Resource = "max_listener_credentials"              //nolint:gosec // G101: names a quota field, not a credential.
	ListenerCredentialsPerListener  Resource = "max_listener_credentials_per_listener" //nolint:gosec // G101: names a quota field, not a credential.
	ScriptSourceBytes               Resource = "max_script_source_bytes"
	ScriptRevisionsPerListener      Resource = "max_script_revisions_per_listener"
	WebhookSubscriptionsPerListener Resource = "max_webhook_subscriptions_per_listener"
	SMTPRelays                      Resource = "max_smtp_relays"
	StorageIntegrations             Resource = "max_storage_integrations"
	HTTPEndpoints                   Resource = "max_http_endpoints"
	AutoReplyTemplates              Resource = "max_auto_reply_templates"
	ManualSuppressions              Resource = "max_manual_tenant_suppressions"
	RecipientSets                   Resource = "max_recipient_sets"
	RecipientSetMembers             Resource = "max_recipient_set_members"
	RecipientSetMembersPerSet       Resource = "max_recipient_set_members_per_set"
	DedicatedIPLeases               Resource = "max_dedicated_ip_leases"
	DedicatedIPAddresses            Resource = "max_dedicated_ip_addresses"
)

// Error is a write refused because it would pass a limit. Usage is the count before the write, so
// the caller can report how far over the workspace is.
type Error struct {
	Resource Resource
	Limit    int64
	Usage    int64
}

// Error implements the error interface.
func (e *Error) Error() string {
	return fmt.Sprintf("quota exceeded: %s (usage %d, limit %d)", e.Resource, e.Usage, e.Limit)
}

// IsExceeded reports whether err is a write refused because it would pass a limit.
func IsExceeded(err error) bool {
	var exceeded *Error
	return errors.As(err, &exceeded)
}

// Queries reads the limits and the counts the enforcer compares. *db.Queries and a transaction's
// db.Querier implement it.
type Queries interface {
	GetEffectiveTenantQuotas(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, error)
	GetTenantQuotaUsage(ctx context.Context, tenantID uuid.UUID) (db.GetTenantQuotaUsageRow, error)
	CountListenerCredentialsByListener(ctx context.Context, listenerID uuid.UUID) (int64, error)
	CountWebhookSubscriptionsByListener(ctx context.Context, listenerID uuid.UUID) (int64, error)
	CountRecipientSetMembers(ctx context.Context, recipientSetID uuid.UUID) (int64, error)
	CountIPAddressesByPool(ctx context.Context, poolID *uuid.UUID) (int64, error)
	ListDedicatedIPLeasesByPool(ctx context.Context, poolID uuid.UUID) ([]db.DedicatedIpLease, error)
}

// Enforcer answers whether a workspace may create one more resource.
type Enforcer struct {
	queries Queries
}

// New returns an Enforcer reading queries.
func New(queries Queries) (*Enforcer, error) {
	if queries == nil {
		return nil, errors.New("quota: queries are required")
	}
	return &Enforcer{queries: queries}, nil
}

// CheckResourceCreate refuses one more resource of a kind that has a simple workspace-wide count.
func (e *Enforcer) CheckResourceCreate(ctx context.Context, tenantID uuid.UUID, resource Resource) error {
	limits, usage, err := e.limitsAndUsage(ctx, tenantID)
	if err != nil {
		return err
	}
	limit, current, ok := limitAndUsage(resource, limits, usage)
	if !ok {
		return nil
	}
	return enforce(resource, limit, current, 1)
}

// CheckListenerCreate refuses one more listener of the given kind.
func (e *Enforcer) CheckListenerCreate(ctx context.Context, tenantID uuid.UUID, listenerType string) error {
	limits, usage, err := e.limitsAndUsage(ctx, tenantID)
	if err != nil {
		return err
	}
	switch strings.TrimSpace(listenerType) {
	case ListenerSubmission:
		return enforce(SubmissionListeners, limits.MaxSubmissionListeners, usage.SubmissionListeners, 1)
	case ListenerMTA:
		return enforce(MTAListeners, limits.MaxMtaListeners, usage.MtaListeners, 1)
	default:
		return nil
	}
}

// CheckListenerCredentialCreate refuses a credential that would pass the workspace's total or the
// listener's own limit.
func (e *Enforcer) CheckListenerCredentialCreate(ctx context.Context, tenantID, listenerID uuid.UUID) error {
	limits, usage, err := e.limitsAndUsage(ctx, tenantID)
	if err != nil {
		return err
	}
	if err := enforce(ListenerCredentials, limits.MaxListenerCredentials, usage.ListenerCredentials, 1); err != nil {
		return err
	}
	count, err := e.queries.CountListenerCredentialsByListener(ctx, listenerID)
	if err != nil {
		return fmt.Errorf("quota: count listener credentials: %w", err)
	}
	return enforce(ListenerCredentialsPerListener, limits.MaxListenerCredentialsPerListener, count, 1)
}

// CheckWebhookSubscriptionCreate refuses a subscription that would pass the listener's limit.
func (e *Enforcer) CheckWebhookSubscriptionCreate(ctx context.Context, tenantID, listenerID uuid.UUID) error {
	limits, err := e.queries.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("quota: read limits: %w", err)
	}
	count, err := e.queries.CountWebhookSubscriptionsByListener(ctx, listenerID)
	if err != nil {
		return fmt.Errorf("quota: count webhook subscriptions: %w", err)
	}
	return enforce(WebhookSubscriptionsPerListener, limits.MaxWebhookSubscriptionsPerListener, count, 1)
}

// CheckScriptRevisionCreate refuses a draft whose source is larger than the workspace's cap. The cap
// can only tighten the compiled sandbox limit.
func (e *Enforcer) CheckScriptRevisionCreate(ctx context.Context, tenantID uuid.UUID, sourceBytes int) error {
	limits, err := e.queries.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("quota: read limits: %w", err)
	}
	if limits.MaxScriptSourceBytes >= 0 && int64(sourceBytes) > int64(limits.MaxScriptSourceBytes) {
		return &Error{Resource: ScriptSourceBytes, Limit: int64(limits.MaxScriptSourceBytes), Usage: int64(sourceBytes)}
	}
	return nil
}

// ScriptRevisionRetention returns how many revisions each listener keeps. It is a retention cap, not
// a creation limit: creating a revision prunes the oldest beyond it, never the published one. A
// negative value keeps every revision.
func (e *Enforcer) ScriptRevisionRetention(ctx context.Context, tenantID uuid.UUID) (int32, error) {
	limits, err := e.queries.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return 0, fmt.Errorf("quota: read limits: %w", err)
	}
	return limits.MaxScriptRevisionsPerListener, nil
}

// CheckRecipientSetMembersCreate refuses an addition that would pass the workspace's total member
// limit or the set's own.
func (e *Enforcer) CheckRecipientSetMembersCreate(ctx context.Context, tenantID, recipientSetID uuid.UUID, increment int64) error {
	if increment <= 0 {
		return nil
	}
	limits, usage, err := e.limitsAndUsage(ctx, tenantID)
	if err != nil {
		return err
	}
	if err := enforce(RecipientSetMembers, limits.MaxRecipientSetMembers, usage.RecipientSetMembers, increment); err != nil {
		return err
	}
	count, err := e.queries.CountRecipientSetMembers(ctx, recipientSetID)
	if err != nil {
		return fmt.Errorf("quota: count recipient set members: %w", err)
	}
	return enforce(RecipientSetMembersPerSet, limits.MaxRecipientSetMembersPerSet, count, increment)
}

// CheckDedicatedIPLeaseCreate refuses a lease that would pass the workspace's lease limit or take
// more addresses than its address limit allows once the pool's addresses are counted.
func (e *Enforcer) CheckDedicatedIPLeaseCreate(ctx context.Context, tenantID, poolID uuid.UUID) error {
	limits, usage, err := e.limitsAndUsage(ctx, tenantID)
	if err != nil {
		return err
	}
	if err := enforce(DedicatedIPLeases, limits.MaxDedicatedIpLeases, usage.DedicatedIpLeases, 1); err != nil {
		return err
	}
	count, err := e.queries.CountIPAddressesByPool(ctx, &poolID)
	if err != nil {
		return fmt.Errorf("quota: count pool addresses: %w", err)
	}
	return enforce(DedicatedIPAddresses, limits.MaxDedicatedIpAddresses, usage.DedicatedIpAddresses, count)
}

// CheckDedicatedIPAddressCreate refuses adding an address to a pool while any tenant leasing it is
// at its address limit.
func (e *Enforcer) CheckDedicatedIPAddressCreate(ctx context.Context, poolID uuid.UUID) error {
	leases, err := e.queries.ListDedicatedIPLeasesByPool(ctx, poolID)
	if err != nil {
		return fmt.Errorf("quota: list pool leases: %w", err)
	}
	for _, lease := range leases {
		limits, usage, err := e.limitsAndUsage(ctx, lease.TenantID)
		if err != nil {
			return err
		}
		if err := enforce(DedicatedIPAddresses, limits.MaxDedicatedIpAddresses, usage.DedicatedIpAddresses, 1); err != nil {
			return err
		}
	}
	return nil
}

// CheckDomainCreate refuses one more domain.
func (e *Enforcer) CheckDomainCreate(ctx context.Context, tenantID uuid.UUID) error {
	return e.CheckResourceCreate(ctx, tenantID, Domains)
}

// CheckInboundRouteCreate refuses one more inbound route.
func (e *Enforcer) CheckInboundRouteCreate(ctx context.Context, tenantID uuid.UUID) error {
	return e.CheckResourceCreate(ctx, tenantID, InboundRoutes)
}

// CheckSMTPRelayCreate refuses one more SMTP relay.
func (e *Enforcer) CheckSMTPRelayCreate(ctx context.Context, tenantID uuid.UUID) error {
	return e.CheckResourceCreate(ctx, tenantID, SMTPRelays)
}

// CheckStorageIntegrationCreate refuses one more storage integration.
func (e *Enforcer) CheckStorageIntegrationCreate(ctx context.Context, tenantID uuid.UUID) error {
	return e.CheckResourceCreate(ctx, tenantID, StorageIntegrations)
}

// CheckWebhookEndpointCreate refuses one more webhook endpoint.
func (e *Enforcer) CheckWebhookEndpointCreate(ctx context.Context, tenantID uuid.UUID) error {
	return e.CheckResourceCreate(ctx, tenantID, HTTPEndpoints)
}

// CheckAutoReplyTemplateCreate refuses one more auto-reply template.
func (e *Enforcer) CheckAutoReplyTemplateCreate(ctx context.Context, tenantID uuid.UUID) error {
	return e.CheckResourceCreate(ctx, tenantID, AutoReplyTemplates)
}

// CheckManualSuppressionCreate refuses one more manual workspace suppression.
func (e *Enforcer) CheckManualSuppressionCreate(ctx context.Context, tenantID uuid.UUID) error {
	return e.CheckResourceCreate(ctx, tenantID, ManualSuppressions)
}

// CheckRecipientSetCreate refuses one more recipient set.
func (e *Enforcer) CheckRecipientSetCreate(ctx context.Context, tenantID uuid.UUID) error {
	return e.CheckResourceCreate(ctx, tenantID, RecipientSets)
}

// limitsAndUsage reads the workspace's effective limits and its current usage.
func (e *Enforcer) limitsAndUsage(ctx context.Context, tenantID uuid.UUID) (db.GetEffectiveTenantQuotasRow, db.GetTenantQuotaUsageRow, error) {
	limits, err := e.queries.GetEffectiveTenantQuotas(ctx, tenantID)
	if err != nil {
		return db.GetEffectiveTenantQuotasRow{}, db.GetTenantQuotaUsageRow{}, fmt.Errorf("quota: read limits: %w", err)
	}
	usage, err := e.queries.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return db.GetEffectiveTenantQuotasRow{}, db.GetTenantQuotaUsageRow{}, fmt.Errorf("quota: read usage: %w", err)
	}
	return limits, usage, nil
}

// limitAndUsage maps a simple counted resource to its limit and current usage. It reports false for
// resources that have a dedicated check.
func limitAndUsage(resource Resource, limits db.GetEffectiveTenantQuotasRow, usage db.GetTenantQuotaUsageRow) (int32, int64, bool) {
	switch resource {
	case Domains:
		return limits.MaxDomains, usage.Domains, true
	case InboundRoutes:
		return limits.MaxInboundRoutes, usage.InboundRoutes, true
	case SMTPRelays:
		return limits.MaxSmtpRelays, usage.SmtpRelays, true
	case StorageIntegrations:
		return limits.MaxStorageIntegrations, usage.StorageIntegrations, true
	case HTTPEndpoints:
		return limits.MaxHTTPEndpoints, usage.HTTPEndpoints, true
	case AutoReplyTemplates:
		return limits.MaxAutoReplyTemplates, usage.AutoReplyTemplates, true
	case ManualSuppressions:
		return limits.MaxManualTenantSuppressions, usage.ManualTenantSuppressions, true
	case RecipientSets:
		return limits.MaxRecipientSets, usage.RecipientSets, true
	case RecipientSetMembers:
		return limits.MaxRecipientSetMembers, usage.RecipientSetMembers, true
	case DedicatedIPLeases:
		return limits.MaxDedicatedIpLeases, usage.DedicatedIpLeases, true
	case DedicatedIPAddresses:
		return limits.MaxDedicatedIpAddresses, usage.DedicatedIpAddresses, true
	default:
		return -1, 0, false
	}
}

// enforce refuses a write that would pass limit. A negative limit is unlimited, and a non-positive
// increment never exceeds anything.
func enforce(resource Resource, limit int32, usage, increment int64) error {
	if limit < 0 || increment <= 0 {
		return nil
	}
	if usage+increment <= int64(limit) {
		return nil
	}
	return &Error{Resource: resource, Limit: int64(limit), Usage: usage}
}
