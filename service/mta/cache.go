// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/jackc/pgx/v5"

	"corbie.sh/routing/recipientsets"
	db "corbie.sh/store/postgres/gen"
	dbclone "corbie.sh/store/postgres/rowclone"
)

const (
	// featureInboundSpamScan is the tenant feature that enables Rspamd scanning
	// of a workspace's inbound mail.
	featureInboundSpamScan = "inbound_spam_scan"

	mtaListenerCacheSize = 2048
	mtaListenerTTL       = 5 * time.Minute

	mtaAutoReplyTemplateCacheSize = 1024
	mtaAutoReplyTemplateTTL       = 5 * time.Minute

	mtaRspamdEntitlementCacheSize = 4096
	mtaRspamdEntitlementTTL       = 30 * time.Second

	mtaTenantHoldsCacheSize = 4096
	mtaTenantHoldsTTL       = 5 * time.Second

	mtaRecipientSetCacheSize = 4096
	mtaRecipientSetTTL       = 30 * time.Second

	// Authorization reads (inbound routes, verified forward destinations, and
	// auto-reply sending domains) are cached only briefly, like the tenant's
	// holds: a deleted route, an unverified destination, or a held workspace
	// takes effect on every replica within mtaAuthorizationTTL.
	mtaAuthorizationCacheSize = 8192
	mtaAuthorizationTTL       = 5 * time.Second

	// The shared IP pool list routes tasks. A pool leaves it when it starts
	// draining, and egress keeps delivering draining pools, so a briefly stale
	// list never strands a task.
	mtaIPPoolCacheSize = 64
	mtaIPPoolTTL       = 5 * time.Second
)

type recipientSetMemberQueryStore interface {
	ListRecipientSetMembersByTenant(context.Context, uuid.UUID) ([]db.ListRecipientSetMembersByTenantRow, error)
}

type recipientSetSnapshotResolver interface {
	RecipientSetSnapshot(context.Context, uuid.UUID) (recipientsets.Snapshot, error)
}

type tenantSuspensionStore interface {
	GetTenantHolds(context.Context, uuid.UUID) (db.GetTenantHoldsRow, error)
	// The once-per-hold owner notice: when the outbound hold began, who owns the workspace, and
	// the queue the notice goes on.
	GetTenantOutboundHoldSince(context.Context, uuid.UUID) (db.GetTenantOutboundHoldSinceRow, error)
	ListActiveWorkspaceOwnerEmails(context.Context, uuid.UUID) ([]db.ListActiveWorkspaceOwnerEmailsRow, error)
	EnqueueSystemMailJob(context.Context, db.EnqueueSystemMailJobParams) (db.SystemMailJob, error)
}

// ipPoolAuthorizer reads whether a workspace may deliver through a pool: the pool's status and
// whether the workspace holds its lease. *db.Queries implements it.
type ipPoolAuthorizer interface {
	GetIPPoolDeliveryAuthorization(context.Context, db.GetIPPoolDeliveryAuthorizationParams) (db.GetIPPoolDeliveryAuthorizationRow, error)
}

type cachedInboundRouteResolver struct {
	queries            inboundRouteResolver
	listeners          *expirable.LRU[uuid.UUID, db.Listener]
	autoReplyTemplates *expirable.LRU[db.GetAutoReplyTemplateByRefParams, db.AutoReplyTemplate]
	rspamdEntitlements *expirable.LRU[db.GetTenantFeatureParams, bool]
	holds              *expirable.LRU[uuid.UUID, db.GetTenantHoldsRow]
	recipientSets      *expirable.LRU[uuid.UUID, recipientsets.Snapshot]
	// routes caches misses too, so mail for unserved domains does not reach
	// the database on every RCPT.
	routes              *expirable.LRU[string, cachedInboundRoute]
	forwardDestinations *expirable.LRU[db.GetVerifiedSMTPForwardDestinationByRefParams, db.SmtpForwardDestination]
	domains             *expirable.LRU[db.GetDomainByNameParams, db.Domain]
	ipPools             *expirable.LRU[string, []db.ListIPPoolsByStreamTypeRow]
	poolAuthorizations  *expirable.LRU[db.GetIPPoolDeliveryAuthorizationParams, db.GetIPPoolDeliveryAuthorizationRow]
}

type cachedInboundRoute struct {
	route db.InboundRoute
	found bool
}

func newCachedInboundRouteResolver(queries inboundRouteResolver) *cachedInboundRouteResolver {
	return newCachedInboundRouteResolverWithAuthorizationTTL(queries, mtaAuthorizationTTL)
}

// newCachedInboundRouteResolverWithAuthorizationTTL lets tests bound the
// authorization staleness window without waiting for the production TTL.
func newCachedInboundRouteResolverWithAuthorizationTTL(queries inboundRouteResolver, authorizationTTL time.Duration) *cachedInboundRouteResolver {
	return &cachedInboundRouteResolver{
		queries:            queries,
		listeners:          expirable.NewLRU[uuid.UUID, db.Listener](mtaListenerCacheSize, nil, mtaListenerTTL),
		autoReplyTemplates: expirable.NewLRU[db.GetAutoReplyTemplateByRefParams, db.AutoReplyTemplate](mtaAutoReplyTemplateCacheSize, nil, mtaAutoReplyTemplateTTL),
		rspamdEntitlements: expirable.NewLRU[db.GetTenantFeatureParams, bool](mtaRspamdEntitlementCacheSize, nil, mtaRspamdEntitlementTTL),
		holds:              expirable.NewLRU[uuid.UUID, db.GetTenantHoldsRow](mtaTenantHoldsCacheSize, nil, mtaTenantHoldsTTL),
		recipientSets:      expirable.NewLRU[uuid.UUID, recipientsets.Snapshot](mtaRecipientSetCacheSize, nil, mtaRecipientSetTTL),
		routes:             expirable.NewLRU[string, cachedInboundRoute](mtaAuthorizationCacheSize, nil, authorizationTTL),
		forwardDestinations: expirable.NewLRU[db.GetVerifiedSMTPForwardDestinationByRefParams, db.SmtpForwardDestination](
			mtaAuthorizationCacheSize, nil, authorizationTTL),
		domains: expirable.NewLRU[db.GetDomainByNameParams, db.Domain](mtaAuthorizationCacheSize, nil, authorizationTTL),
		ipPools: expirable.NewLRU[string, []db.ListIPPoolsByStreamTypeRow](mtaIPPoolCacheSize, nil, mtaIPPoolTTL),
		poolAuthorizations: expirable.NewLRU[db.GetIPPoolDeliveryAuthorizationParams, db.GetIPPoolDeliveryAuthorizationRow](
			mtaAuthorizationCacheSize, nil, authorizationTTL),
	}
}

// GetTenantFeature returns whether the tenant has the requested feature after verifying tenant ownership.
func (c *cachedInboundRouteResolver) GetTenantFeature(ctx context.Context, arg db.GetTenantFeatureParams) (bool, error) {
	if cached, ok := c.rspamdEntitlements.Get(arg); ok {
		return cached, nil
	}

	enabled, err := c.queries.GetTenantFeature(ctx, arg)
	if err != nil {
		return false, err
	}

	c.rspamdEntitlements.Add(arg, enabled)
	return enabled, nil
}

// GetTenantHolds implements the GetTenantHolds control-plane operation for the calling tenant.
func (c *cachedInboundRouteResolver) GetTenantHolds(ctx context.Context, tenantID uuid.UUID) (db.GetTenantHoldsRow, error) {
	if cached, ok := c.holds.Get(tenantID); ok {
		return cached, nil
	}
	queries, ok := c.queries.(tenantSuspensionStore)
	if !ok {
		return db.GetTenantHoldsRow{}, nil
	}
	holds, err := queries.GetTenantHolds(ctx, tenantID)
	if err != nil {
		return db.GetTenantHoldsRow{}, err
	}
	c.holds.Add(tenantID, holds)
	return holds, nil
}

// GetIPPoolDeliveryAuthorization returns the pool's status and whether the workspace leases it,
// cached for the authorization TTL. A store that cannot answer refuses, so the check fails closed.
func (c *cachedInboundRouteResolver) GetIPPoolDeliveryAuthorization(ctx context.Context, arg db.GetIPPoolDeliveryAuthorizationParams) (db.GetIPPoolDeliveryAuthorizationRow, error) {
	if cached, ok := c.poolAuthorizations.Get(arg); ok {
		return cached, nil
	}
	queries, ok := c.queries.(ipPoolAuthorizer)
	if !ok {
		return db.GetIPPoolDeliveryAuthorizationRow{}, errors.New("smtp mta: the store cannot authorize pool delivery")
	}
	authorization, err := queries.GetIPPoolDeliveryAuthorization(ctx, arg)
	if err != nil {
		return db.GetIPPoolDeliveryAuthorizationRow{}, err
	}
	c.poolAuthorizations.Add(arg, authorization)
	return authorization, nil
}

// GetAutoReplyTemplateByRef returns the requested auto reply template by ref after verifying tenant ownership.
func (c *cachedInboundRouteResolver) GetAutoReplyTemplateByRef(ctx context.Context, arg db.GetAutoReplyTemplateByRefParams) (db.AutoReplyTemplate, error) {
	if cached, ok := c.autoReplyTemplates.Get(arg); ok {
		return dbclone.AutoReplyTemplate(cached), nil
	}

	template, err := c.queries.GetAutoReplyTemplateByRef(ctx, arg)
	if err != nil {
		return db.AutoReplyTemplate{}, err
	}

	template = dbclone.AutoReplyTemplate(template)
	c.autoReplyTemplates.Add(arg, template)
	return dbclone.AutoReplyTemplate(template), nil
}

// GetVerifiedSMTPForwardDestinationByRef returns the requested verified SMTP forward destination by ref after verifying tenant ownership.
func (c *cachedInboundRouteResolver) GetVerifiedSMTPForwardDestinationByRef(ctx context.Context, arg db.GetVerifiedSMTPForwardDestinationByRefParams) (db.SmtpForwardDestination, error) {
	// Destination verification authorizes a forwarding side effect, so it is
	// cached for mtaAuthorizationTTL only. Lookup failures are never cached.
	if cached, ok := c.forwardDestinations.Get(arg); ok {
		return dbclone.SMTPForwardDestination(cached), nil
	}
	resolver, ok := c.queries.(smtpForwardDestinationResolver)
	if !ok {
		return db.SmtpForwardDestination{}, fmt.Errorf("SMTP forward destination resolver is not configured")
	}
	destination, err := resolver.GetVerifiedSMTPForwardDestinationByRef(ctx, arg)
	if err != nil {
		return db.SmtpForwardDestination{}, err
	}
	c.forwardDestinations.Add(arg, dbclone.SMTPForwardDestination(destination))
	return destination, nil
}

// GetDomainByName returns the requested domain by name after verifying tenant ownership.
func (c *cachedInboundRouteResolver) GetDomainByName(ctx context.Context, arg db.GetDomainByNameParams) (db.Domain, error) {
	// Domain status is an authorization decision, so it is cached for
	// mtaAuthorizationTTL only.
	if cached, ok := c.domains.Get(arg); ok {
		return dbclone.Domain(cached), nil
	}
	domain, err := c.queries.GetDomainByName(ctx, arg)
	if err != nil {
		return db.Domain{}, err
	}
	c.domains.Add(arg, dbclone.Domain(domain))
	return dbclone.Domain(domain), nil
}

// GetFeedbackDeliveryRefByTokenHash returns the requested feedback delivery ref by token hash after verifying tenant ownership.
func (c *cachedInboundRouteResolver) GetFeedbackDeliveryRefByTokenHash(ctx context.Context, tokenHash []byte) (db.FeedbackDeliveryRef, error) {
	return c.queries.GetFeedbackDeliveryRefByTokenHash(ctx, tokenHash)
}

// GetForwardingSRSRefByTokenHash returns the requested forwarding srs ref by token hash after verifying tenant ownership.
func (c *cachedInboundRouteResolver) GetForwardingSRSRefByTokenHash(ctx context.Context, tokenHash []byte) (db.ForwardingSrsRef, error) {
	return c.queries.GetForwardingSRSRefByTokenHash(ctx, tokenHash)
}

// UpsertMTARecipientOutcome implements the UpsertMTARecipientOutcome control-plane operation for the calling tenant.
func (c *cachedInboundRouteResolver) UpsertMTARecipientOutcome(ctx context.Context, arg db.UpsertMTARecipientOutcomeParams) (db.MtaRecipientOutcome, error) {
	return c.queries.UpsertMTARecipientOutcome(ctx, arg)
}

// InsertSRSReturnReceiptAndOutbox implements the InsertSRSReturnReceiptAndOutbox control-plane operation for the calling tenant.
func (c *cachedInboundRouteResolver) InsertSRSReturnReceiptAndOutbox(ctx context.Context, arg db.InsertSRSReturnReceiptAndOutboxParams) (bool, error) {
	return c.queries.InsertSRSReturnReceiptAndOutbox(ctx, arg)
}

// ClaimNextGeneratedTaskOutbox claims the tenant-scoped next generated task outbox after verifying tenant ownership.
func (c *cachedInboundRouteResolver) ClaimNextGeneratedTaskOutbox(ctx context.Context, arg db.ClaimNextGeneratedTaskOutboxParams) (db.SmtpGeneratedTaskOutbox, error) {
	return c.queries.ClaimNextGeneratedTaskOutbox(ctx, arg)
}

// CompleteGeneratedTaskOutbox implements the CompleteGeneratedTaskOutbox control-plane operation for the calling tenant.
func (c *cachedInboundRouteResolver) CompleteGeneratedTaskOutbox(ctx context.Context, arg db.CompleteGeneratedTaskOutboxParams) (int64, error) {
	return c.queries.CompleteGeneratedTaskOutbox(ctx, arg)
}

// RetryGeneratedTaskOutbox implements the RetryGeneratedTaskOutbox control-plane operation for the calling tenant.
func (c *cachedInboundRouteResolver) RetryGeneratedTaskOutbox(ctx context.Context, arg db.RetryGeneratedTaskOutboxParams) (int64, error) {
	return c.queries.RetryGeneratedTaskOutbox(ctx, arg)
}

// GeneratedTaskOutboxBacklog reports the owner's undispatched generated tasks, for the outbox's
// backlog gauges.
func (c *cachedInboundRouteResolver) GeneratedTaskOutboxBacklog(ctx context.Context, ownerService string) (db.GeneratedTaskOutboxBacklogRow, error) {
	return c.queries.GeneratedTaskOutboxBacklog(ctx, ownerService)
}

// DeleteFinishedGeneratedTaskOutbox deletes the specified finished generated task outbox after verifying tenant ownership.
func (c *cachedInboundRouteResolver) DeleteFinishedGeneratedTaskOutbox(ctx context.Context, arg db.DeleteFinishedGeneratedTaskOutboxParams) (int64, error) {
	return c.queries.DeleteFinishedGeneratedTaskOutbox(ctx, arg)
}

// GetInboundRouteByDomain returns the requested inbound route by domain after verifying tenant ownership.
func (c *cachedInboundRouteResolver) GetInboundRouteByDomain(ctx context.Context, domainName string) (db.InboundRoute, error) {
	// Route existence and verification authorize recipient acceptance, so a
	// result is kept for mtaAuthorizationTTL only. A missing route is cached
	// as pgx.ErrNoRows; any other lookup failure is not cached.
	if cached, ok := c.routes.Get(domainName); ok {
		if !cached.found {
			return db.InboundRoute{}, pgx.ErrNoRows
		}
		return dbclone.InboundRoute(cached.route), nil
	}
	route, err := c.queries.GetInboundRouteByDomain(ctx, domainName)
	if errors.Is(err, pgx.ErrNoRows) {
		c.routes.Add(domainName, cachedInboundRoute{})
		return db.InboundRoute{}, err
	}
	if err != nil {
		return db.InboundRoute{}, err
	}
	c.routes.Add(domainName, cachedInboundRoute{route: dbclone.InboundRoute(route), found: true})
	return dbclone.InboundRoute(route), nil
}

// GetListener returns the requested listener after verifying tenant ownership.
func (c *cachedInboundRouteResolver) GetListener(ctx context.Context, id uuid.UUID) (db.Listener, error) {
	if cached, ok := c.listeners.Get(id); ok {
		return dbclone.Listener(cached), nil
	}

	listener, err := c.queries.GetListener(ctx, id)
	if err != nil {
		return db.Listener{}, err
	}

	listener = dbclone.Listener(listener)
	c.listeners.Add(id, listener)
	return dbclone.Listener(listener), nil
}

// ListIPPoolsByStreamType lists iP pools by stream type visible to the calling tenant.
func (c *cachedInboundRouteResolver) ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	if cached, ok := c.ipPools.Get(streamType); ok {
		return dbclone.IPPools(cached), nil
	}
	pools, err := c.queries.ListIPPoolsByStreamType(ctx, streamType)
	if err != nil {
		return nil, err
	}
	// An empty list is not cached, so a newly provisioned pool is used
	// immediately rather than after the TTL.
	if len(pools) > 0 {
		c.ipPools.Add(streamType, dbclone.IPPools(pools))
	}
	return dbclone.IPPools(pools), nil
}

// RecipientSetSnapshot implements the RecipientSetSnapshot control-plane operation for the calling tenant.
func (c *cachedInboundRouteResolver) RecipientSetSnapshot(ctx context.Context, tenantID uuid.UUID) (recipientsets.Snapshot, error) {
	if cached, ok := c.recipientSets.Get(tenantID); ok {
		return recipientsets.CloneSnapshot(cached), nil
	}
	queries, ok := c.queries.(recipientSetMemberQueryStore)
	if !ok {
		return recipientsets.Snapshot{}, nil
	}
	rows, err := queries.ListRecipientSetMembersByTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	snapshot := recipientSetSnapshotFromRows(rows)
	c.recipientSets.Add(tenantID, recipientsets.CloneSnapshot(snapshot))
	return recipientsets.CloneSnapshot(snapshot), nil
}

func recipientSetSnapshotFromRows(rows []db.ListRecipientSetMembersByTenantRow) recipientsets.Snapshot {
	snapshot := make(recipientsets.Snapshot)
	for _, row := range rows {
		setRef := strings.TrimSpace(row.SetRef)
		if setRef == "" {
			continue
		}
		address, ok := recipientsets.NormalizeAddress(row.EmailAddress)
		if !ok {
			continue
		}
		members := snapshot[setRef]
		if members == nil {
			members = make(map[string]struct{})
			snapshot[setRef] = members
		}
		members[address] = struct{}{}
	}
	return snapshot
}
