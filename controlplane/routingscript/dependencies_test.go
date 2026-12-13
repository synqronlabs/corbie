// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"strings"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

func usableResolver(t *testing.T) fakeResolverQueries {
	t.Helper()
	verified := "verified"
	return fakeResolverQueries{
		lease:    db.GetDedicatedIPLeaseByRefRow{Ref: "vip", StreamType: "transactional", PoolID: mustUUID(t, activationPoolID)},
		relay:    db.SmtpRelay{RelayRef: "hub", IsActive: pointer(true)},
		storage:  db.StorageIntegration{StorageRef: "archive", IsActive: pointer(true)},
		endpoint: db.WebhookEndpoint{WebhookRef: "hook", IsActive: true},
		template: db.AutoReplyTemplate{TemplateRef: "welcome", FromAddress: "reply@acme.example", IsActive: pointer(true)},
		forward:  db.SmtpForwardDestination{DestinationRef: "owner", VerificationStatus: "verified"},
		set:      db.RecipientSet{SetRef: "vip-people"},
		domain:   db.Domain{DomainName: "acme.example", Status: &verified, DkimVerified: pointer(true)},
	}
}

func resolver(t *testing.T, queries *fakeResolverQueries) scriptResolver {
	t.Helper()
	listener := testListener(mailfacts.ListenerMTA)
	return scriptResolver{queries: queries, tenantID: listener.TenantID, listener: listener}
}

func TestResolverAcceptsUsableResources(t *testing.T) {
	queries := usableResolver(t)
	r := resolver(t, &queries)
	tests := []struct {
		kind policy.DepKind
		name string
		want string
	}{
		{policy.DepForward, "owner", "owner"},
		{policy.DepRelay, "hub", "hub"},
		{policy.DepStorage, "archive", "archive"},
		{policy.DepEndpoint, "hook", "hook"},
		{policy.DepTemplate, "welcome", "welcome"},
		{policy.DepPool, "vip", activationPoolID},
		{policy.DepSets, "vip-people", "vip-people"},
	}
	for _, test := range tests {
		t.Run(string(test.kind), func(t *testing.T) {
			got, err := r.Resolve(context.Background(), test.kind, test.name)
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

func TestResolverRefusesUnusableResources(t *testing.T) {
	verified := "verified"
	tests := []struct {
		name    string
		kind    policy.DepKind
		ref     string
		mutate  func(*fakeResolverQueries)
		message string
	}{
		{
			name: "inactive relay", kind: policy.DepRelay, ref: "hub",
			mutate:  func(q *fakeResolverQueries) { q.relay.IsActive = pointer(false) },
			message: `relay "hub" is inactive`,
		},
		{
			name: "unknown relay", kind: policy.DepRelay, ref: "hub",
			mutate:  func(q *fakeResolverQueries) { q.relayErr = errNoRows },
			message: `relay "hub" does not exist for this tenant`,
		},
		{
			name: "inactive storage", kind: policy.DepStorage, ref: "archive",
			mutate:  func(q *fakeResolverQueries) { q.storage.IsActive = pointer(false) },
			message: `storage integration "archive" is inactive`,
		},
		{
			name: "inactive endpoint", kind: policy.DepEndpoint, ref: "hook",
			mutate:  func(q *fakeResolverQueries) { q.endpoint.IsActive = false },
			message: `endpoint "hook" is inactive`,
		},
		{
			name: "unverified forward destination", kind: policy.DepForward, ref: "owner",
			mutate:  func(q *fakeResolverQueries) { q.forward.VerificationStatus = "pending" },
			message: `forward destination "owner" is not verified`,
		},
		{
			name: "inactive template", kind: policy.DepTemplate, ref: "welcome",
			mutate:  func(q *fakeResolverQueries) { q.template.IsActive = pointer(false) },
			message: `auto-reply template "welcome" is inactive`,
		},
		{
			name: "template on an unverified domain", kind: policy.DepTemplate, ref: "welcome",
			mutate:  func(q *fakeResolverQueries) { q.domain.Status = pointer("pending") },
			message: `tenant sending domain "acme.example" is not verified`,
		},
		{
			name: "template on an unsigned domain", kind: policy.DepTemplate, ref: "welcome",
			mutate:  func(q *fakeResolverQueries) { q.domain.DkimVerified = pointer(false) },
			message: `tenant sending domain "acme.example" is not DKIM verified`,
		},
		{
			name: "template from a foreign domain", kind: policy.DepTemplate, ref: "welcome",
			mutate:  func(q *fakeResolverQueries) { q.domainErr = errNoRows },
			message: `tenant does not own exact sending domain "acme.example"`,
		},
		{
			name: "pool stream mismatch", kind: policy.DepPool, ref: "vip",
			mutate:  func(q *fakeResolverQueries) { q.lease.StreamType = "marketing" },
			message: `pool "vip" stream type marketing does not match the listener stream type transactional`,
		},
		{
			name: "pool not leased", kind: policy.DepPool, ref: "vip",
			mutate:  func(q *fakeResolverQueries) { q.leaseErr = errNoRows },
			message: `pool "vip" is not an active dedicated pool leased to this tenant`,
		},
		{
			name: "unknown recipient set", kind: policy.DepSets, ref: "vip-people",
			mutate:  func(q *fakeResolverQueries) { q.setErr = errNoRows },
			message: `recipient set "vip-people" does not exist for this tenant`,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			queries := usableResolver(t)
			queries.domain.Status = &verified
			test.mutate(&queries)

			_, err := resolver(t, &queries).Resolve(context.Background(), test.kind, test.ref)
			require.Error(t, err)
			require.ErrorIs(t, err, policy.ErrResourceInvalid, "an author's problem is a diagnostic")
			assert.Contains(t, err.Error(), test.message)
		})
	}
}

func TestResolverRefusesAnOversizedTemplate(t *testing.T) {
	queries := usableResolver(t)
	queries.template.TextBody = pointer(strings.Repeat("x", autoReplyTemplateMaxBytes))
	r := resolver(t, &queries)

	_, err := r.Resolve(context.Background(), policy.DepTemplate, "welcome")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeds the 1 MiB size limit")
}

// The validator extracts every declared dependency kind and records the leased pool ID.
func TestValidateExtractsTheDependencyManifest(t *testing.T) {
	engine := newEngine(t)
	queries := usableResolver(t)
	listener := testListener(mailfacts.ListenerMTA)
	source := `local deps = {
  forward = { "owner" },
  relay = { "hub" },
  storage = { "archive" },
  endpoint = { "hook" },
  template = { "welcome" },
  pool = { "vip" },
  sets = { "vip-people" },
}
function handle(mail, corbie)
  return corbie.reject{ reason = "test" }
end`

	report, err := policy.Validate(context.Background(), engine, source, listener.ListenerType, scriptResolver{
		queries: &queries, tenantID: listener.TenantID, listener: listener,
	})
	require.NoError(t, err)
	require.True(t, report.Valid(), "diagnostics: %+v", report.Diagnostics)
	assert.Equal(t, []string{"owner"}, report.Dependencies.Names[policy.DepForward])
	assert.Equal(t, []string{"hub"}, report.Dependencies.Names[policy.DepRelay])
	assert.Equal(t, []string{"archive"}, report.Dependencies.Names[policy.DepStorage])
	assert.Equal(t, []string{"hook"}, report.Dependencies.Names[policy.DepEndpoint])
	assert.Equal(t, []string{"welcome"}, report.Dependencies.Names[policy.DepTemplate])
	assert.Equal(t, []string{"vip"}, report.Dependencies.Names[policy.DepPool])
	assert.Equal(t, []string{"vip-people"}, report.Dependencies.Names[policy.DepSets])
	assert.Equal(t, activationPoolID, report.Dependencies.PoolIDs["vip"])
}

func TestResolverScopesEveryLookupToTheTenant(t *testing.T) {
	queries := &recordingResolver{}
	r := scriptResolver{queries: queries, tenantID: uuid.MustParse("22222222-2222-4222-8222-222222222222"), listener: testListener(mailfacts.ListenerMTA)}

	_, _ = r.Resolve(context.Background(), policy.DepRelay, "hub")
	assert.Equal(t, r.tenantID, queries.relayTenant)
}

// recordingResolver records the tenant a lookup was scoped to.
type recordingResolver struct {
	fakeResolverQueries
	relayTenant uuid.UUID
}

func (r *recordingResolver) GetSMTPRelayByRef(_ context.Context, arg db.GetSMTPRelayByRefParams) (db.SmtpRelay, error) {
	r.relayTenant = arg.TenantID
	return db.SmtpRelay{RelayRef: arg.RelayRef, IsActive: pointer(true)}, nil
}
