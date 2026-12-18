// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	dbclone "corbie.sh/store/postgres/rowclone"
)

func TestCachedInboundRouteResolverCachesNonAuthorizationLookups(t *testing.T) {
	listenerID := uuid.New()
	tenantID := uuid.New()
	verified := true
	domainStatus := verifiedSendingDomainStatus
	templateActive := true
	textBody := "Hi {{ .sender.header.display_name }}"

	store := &countingInboundRouteResolver{
		inboundRoutes: map[string]db.InboundRoute{
			"example.test": {
				TenantID:      tenantID,
				MtaListenerID: listenerID,
				DomainName:    "example.test",
				IsVerified:    &verified,
			},
		},
		listeners: map[uuid.UUID]db.Listener{
			listenerID: {
				ID:           listenerID,
				TenantID:     tenantID,
				ListenerType: "mta",
				StreamType:   "transactional",
			},
		},
		domains: map[db.GetDomainByNameParams]db.Domain{
			{TenantID: tenantID, DomainName: "example.test"}: {
				TenantID:   tenantID,
				DomainName: "example.test",
				Status:     &domainStatus,
			},
		},
		autoReplyTemplates: map[db.GetAutoReplyTemplateByRefParams]db.AutoReplyTemplate{
			{TenantID: tenantID, TemplateRef: "support-v1"}: {
				TenantID:    tenantID,
				TemplateRef: "support-v1",
				Subject:     "Auto: {{ .message.subject }}",
				TextBody:    &textBody,
				Headers:     []byte(`[{"name":"X-Test","value":"ok"}]`),
				IsActive:    &templateActive,
			},
		},
		ipPoolsByStream: map[string][]db.ListIPPoolsByStreamTypeRow{
			"transactional": {{IpPool: db.IpPool{ID: uuid.New(), Name: "shared-a", StreamType: "transactional"}}},
		},
		rspamdEntitlements: map[uuid.UUID]bool{tenantID: true},
		recipientSetRows: map[uuid.UUID][]db.ListRecipientSetMembersByTenantRow{
			tenantID: {{SetRef: "vip", EmailAddress: "user@example.com"}},
		},
	}

	cached := newCachedInboundRouteResolver(store)
	ctx := context.Background()

	route, err := cached.GetInboundRouteByDomain(ctx, "example.test")
	require.NoError(t, err)
	route.DomainName = "mutated.example.test"

	route, err = cached.GetInboundRouteByDomain(ctx, "example.test")
	require.NoError(t, err)
	assert.Equal(t, "example.test", route.DomainName)

	listener, err := cached.GetListener(ctx, listenerID)
	require.NoError(t, err)
	listener.DisplayName = "mutated"

	listener, err = cached.GetListener(ctx, listenerID)
	require.NoError(t, err)
	assert.NotEqual(t, "mutated", listener.DisplayName)

	domain, err := cached.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: "example.test"})
	require.NoError(t, err)
	domain.DomainName = "mutated.example.test"

	domain, err = cached.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: "example.test"})
	require.NoError(t, err)
	assert.Equal(t, "example.test", domain.DomainName)

	templateRow, err := cached.GetAutoReplyTemplateByRef(ctx, db.GetAutoReplyTemplateByRefParams{TenantID: tenantID, TemplateRef: "support-v1"})
	require.NoError(t, err)
	templateRow.Headers[0] = 'x'

	templateRow, err = cached.GetAutoReplyTemplateByRef(ctx, db.GetAutoReplyTemplateByRefParams{TenantID: tenantID, TemplateRef: "support-v1"})
	require.NoError(t, err)
	assert.NotEqual(t, byte('x'), templateRow.Headers[0])

	pools, err := cached.ListIPPoolsByStreamType(ctx, "transactional")
	require.NoError(t, err)
	require.Len(t, pools, 1)
	pools[0].IpPool.Name = "mutated"

	pools, err = cached.ListIPPoolsByStreamType(ctx, "transactional")
	require.NoError(t, err)
	assert.Equal(t, "shared-a", pools[0].IpPool.Name)

	enabled, err := cached.GetTenantFeature(ctx, db.GetTenantFeatureParams{TenantID: tenantID, Feature: featureInboundSpamScan})
	require.NoError(t, err)
	assert.True(t, enabled)

	enabled, err = cached.GetTenantFeature(ctx, db.GetTenantFeatureParams{TenantID: tenantID, Feature: featureInboundSpamScan})
	require.NoError(t, err)
	assert.True(t, enabled)

	snapshot, err := cached.RecipientSetSnapshot(ctx, tenantID)
	require.NoError(t, err)
	require.Contains(t, snapshot, "vip")
	snapshot["vip"]["mutated@example.com"] = struct{}{}

	snapshot, err = cached.RecipientSetSnapshot(ctx, tenantID)
	require.NoError(t, err)
	_, mutated := snapshot["vip"]["mutated@example.com"]
	assert.False(t, mutated)

	assert.Equal(t, 1, store.inboundRouteLookups)
	assert.Equal(t, 1, store.listenerLookups)
	assert.Equal(t, 1, store.domainLookups)
	assert.Equal(t, 1, store.autoReplyTemplateLookups)
	assert.Equal(t, 1, store.ipPoolLookups)
	assert.Equal(t, 1, store.rspamdEntitlementLookups)
	assert.Equal(t, 1, store.recipientSetLookups)
}

// Authorization reads are cached for mtaAuthorizationTTL only: within the
// window a revocation is not yet visible, and after it every lookup sees the
// new state. A missing route is cached too, so unserved domains stop costing
// a database read per RCPT.
func TestCachedInboundRouteResolverBoundsAuthorizationStaleness(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	verified := true
	status := verifiedSendingDomainStatus
	domainKey := db.GetDomainByNameParams{TenantID: tenantID, DomainName: "example.test"}
	store := &countingInboundRouteResolver{
		inboundRoutes: map[string]db.InboundRoute{
			"example.test": {TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test", IsVerified: &verified},
		},
		domains: map[db.GetDomainByNameParams]db.Domain{
			domainKey: {TenantID: tenantID, DomainName: "example.test", Status: &status},
		},
	}
	const ttl = time.Second
	cached := newCachedInboundRouteResolverWithAuthorizationTTL(store, ttl)
	ctx := context.Background()

	route, err := cached.GetInboundRouteByDomain(ctx, "example.test")
	require.NoError(t, err)
	require.True(t, *route.IsVerified)
	domain, err := cached.GetDomainByName(ctx, domainKey)
	require.NoError(t, err)
	require.Equal(t, verifiedSendingDomainStatus, *domain.Status)
	_, err = cached.GetInboundRouteByDomain(ctx, "unserved.test")
	require.ErrorIs(t, err, pgx.ErrNoRows)

	unverified := false
	suspended := "suspended"
	store.inboundRoutes["example.test"] = db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test", IsVerified: &unverified}
	store.domains[domainKey] = db.Domain{TenantID: tenantID, DomainName: "example.test", Status: &suspended}
	store.inboundRoutes["unserved.test"] = db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "unserved.test", IsVerified: &verified}

	route, err = cached.GetInboundRouteByDomain(ctx, "example.test")
	require.NoError(t, err)
	assert.True(t, *route.IsVerified, "within the TTL the cached authorization is served")
	_, err = cached.GetInboundRouteByDomain(ctx, "unserved.test")
	require.ErrorIs(t, err, pgx.ErrNoRows, "a missing route is cached within the TTL")
	assert.Equal(t, 2, store.inboundRouteLookups)
	assert.Equal(t, 1, store.domainLookups)

	time.Sleep(2 * ttl)

	route, err = cached.GetInboundRouteByDomain(ctx, "example.test")
	require.NoError(t, err)
	assert.False(t, *route.IsVerified, "after the TTL a revoked route is seen")
	domain, err = cached.GetDomainByName(ctx, domainKey)
	require.NoError(t, err)
	assert.Equal(t, "suspended", *domain.Status, "after the TTL a suspended domain is seen")
	_, err = cached.GetInboundRouteByDomain(ctx, "unserved.test")
	require.NoError(t, err, "after the TTL a newly added route is served")
}

type countingInboundRouteResolver struct {
	inboundRoutes      map[string]db.InboundRoute
	listeners          map[uuid.UUID]db.Listener
	domains            map[db.GetDomainByNameParams]db.Domain
	autoReplyTemplates map[db.GetAutoReplyTemplateByRefParams]db.AutoReplyTemplate
	ipPoolsByStream    map[string][]db.ListIPPoolsByStreamTypeRow
	rspamdEntitlements map[uuid.UUID]bool
	recipientSetRows   map[uuid.UUID][]db.ListRecipientSetMembersByTenantRow

	inboundRouteLookups      int
	listenerLookups          int
	domainLookups            int
	autoReplyTemplateLookups int
	ipPoolLookups            int
	rspamdEntitlementLookups int
	recipientSetLookups      int
}

func (c *countingInboundRouteResolver) GetInboundRouteByDomain(_ context.Context, domainName string) (db.InboundRoute, error) {
	c.inboundRouteLookups++
	route, ok := c.inboundRoutes[domainName]
	if !ok {
		return db.InboundRoute{}, pgx.ErrNoRows
	}
	return dbclone.InboundRoute(route), nil
}

func (c *countingInboundRouteResolver) GetListener(_ context.Context, id uuid.UUID) (db.Listener, error) {
	c.listenerLookups++
	return dbclone.Listener(c.listeners[id]), nil
}

func (c *countingInboundRouteResolver) ListIPPoolsByStreamType(_ context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	c.ipPoolLookups++
	return dbclone.IPPools(c.ipPoolsByStream[streamType]), nil
}

func (c *countingInboundRouteResolver) GetAutoReplyTemplateByRef(_ context.Context, arg db.GetAutoReplyTemplateByRefParams) (db.AutoReplyTemplate, error) {
	c.autoReplyTemplateLookups++
	return dbclone.AutoReplyTemplate(c.autoReplyTemplates[arg]), nil
}

func (c *countingInboundRouteResolver) GetDomainByName(_ context.Context, arg db.GetDomainByNameParams) (db.Domain, error) {
	c.domainLookups++
	return dbclone.Domain(c.domains[arg]), nil
}

func (c *countingInboundRouteResolver) GetFeedbackDeliveryRefByTokenHash(_ context.Context, _ []byte) (db.FeedbackDeliveryRef, error) {
	return db.FeedbackDeliveryRef{}, pgx.ErrNoRows
}

func (c *countingInboundRouteResolver) GetForwardingSRSRefByTokenHash(_ context.Context, _ []byte) (db.ForwardingSrsRef, error) {
	return db.ForwardingSrsRef{}, pgx.ErrNoRows
}

func (c *countingInboundRouteResolver) UpsertMTARecipientOutcome(_ context.Context, _ db.UpsertMTARecipientOutcomeParams) (db.MtaRecipientOutcome, error) {
	return db.MtaRecipientOutcome{}, nil
}

func (c *countingInboundRouteResolver) InsertSRSReturnReceiptAndOutbox(_ context.Context, _ db.InsertSRSReturnReceiptAndOutboxParams) (bool, error) {
	return true, nil
}

func (c *countingInboundRouteResolver) ClaimNextGeneratedTaskOutbox(_ context.Context, _ db.ClaimNextGeneratedTaskOutboxParams) (db.SmtpGeneratedTaskOutbox, error) {
	return db.SmtpGeneratedTaskOutbox{}, pgx.ErrNoRows
}

func (c *countingInboundRouteResolver) CompleteGeneratedTaskOutbox(_ context.Context, _ db.CompleteGeneratedTaskOutboxParams) (int64, error) {
	return 1, nil
}

func (c *countingInboundRouteResolver) RetryGeneratedTaskOutbox(_ context.Context, _ db.RetryGeneratedTaskOutboxParams) (int64, error) {
	return 1, nil
}

func (c *countingInboundRouteResolver) GeneratedTaskOutboxBacklog(context.Context, string) (db.GeneratedTaskOutboxBacklogRow, error) {
	return db.GeneratedTaskOutboxBacklogRow{}, nil
}

func (c *countingInboundRouteResolver) DeleteFinishedGeneratedTaskOutbox(_ context.Context, _ db.DeleteFinishedGeneratedTaskOutboxParams) (int64, error) {
	return 0, nil
}

func (c *countingInboundRouteResolver) GetTenantFeature(_ context.Context, arg db.GetTenantFeatureParams) (bool, error) {
	c.rspamdEntitlementLookups++
	return c.rspamdEntitlements[arg.TenantID], nil
}

func (c *countingInboundRouteResolver) ListRecipientSetMembersByTenant(_ context.Context, tenantID uuid.UUID) ([]db.ListRecipientSetMembersByTenantRow, error) {
	c.recipientSetLookups++
	rows := append([]db.ListRecipientSetMembersByTenantRow(nil), c.recipientSetRows[tenantID]...)
	return rows, nil
}
