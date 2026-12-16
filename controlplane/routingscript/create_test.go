// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

// A draft with errors is still stored so the author never loses work; it has no bytecode, so it
// can never be published.
func TestCreateStoresAnInvalidDraft(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	q := &fakeQueries{
		reloaded: listener,
		quotas:   db.GetEffectiveTenantQuotasRow{MaxScriptSourceBytes: -1, MaxScriptRevisionsPerListener: -1},
		next:     1,
	}

	_, err := createInTx(context.Background(), q, draft{
		engine: engine, tenantID: listener.TenantID, listener: listener,
		source: "function handle(", createdBy: "user-1",
	})
	require.NoError(t, err)
	require.NotNil(t, q.created)
	assert.Nil(t, q.created.Bytecode, "an invalid draft has no bytecode")
	assert.NotEqual(t, "[]", string(q.created.Validation), "the diagnostics are stored")
	assert.Equal(t, "user-1", q.created.CreatedBy)
	assert.EqualValues(t, 1, q.created.Revision)
}

func TestCreateStoresACompiledDraft(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	q := &fakeQueries{
		reloaded: listener,
		quotas:   db.GetEffectiveTenantQuotasRow{MaxScriptSourceBytes: -1, MaxScriptRevisionsPerListener: -1},
		next:     3,
	}

	_, err := createInTx(context.Background(), q, draft{
		engine: engine, tenantID: listener.TenantID, listener: listener,
		source: "function handle(mail, corbie)\nend", createdBy: "user-1",
	})
	require.NoError(t, err)
	require.NotNil(t, q.created)
	assert.NotNil(t, q.created.Bytecode)
	assert.EqualValues(t, 3, q.created.Revision)
	assert.Equal(t, "[]", string(q.created.Validation))
}

// The workspace's source cap can only tighten the sandbox limit, and a save over it is refused
// before anything is written.
func TestCreateRefusesSourceOverTheWorkspaceCap(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	q := &fakeQueries{
		reloaded: listener,
		quotas:   db.GetEffectiveTenantQuotasRow{MaxScriptSourceBytes: 5},
	}

	_, err := createInTx(context.Background(), q, draft{
		engine: newEngine(t), tenantID: listener.TenantID, listener: listener,
		source: "function handle(mail, corbie)\nend",
	})
	require.ErrorIs(t, err, ErrSourceQuotaExceeded)
	assert.Nil(t, q.created, "a refused draft must not be written")
}

func TestCreatePrunesBeyondTheRetentionCap(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	q := &fakeQueries{
		reloaded: listener,
		quotas:   db.GetEffectiveTenantQuotasRow{MaxScriptSourceBytes: -1, MaxScriptRevisionsPerListener: 3},
		next:     9,
	}

	_, err := createInTx(context.Background(), q, draft{
		engine: engine, tenantID: listener.TenantID, listener: listener,
		source: "function handle(mail, corbie)\nend",
	})
	require.NoError(t, err)
	require.NotNil(t, q.pruned)
	assert.EqualValues(t, 3, q.pruned.KeepCount)
}

func TestCreateStoresALiteralOversizedHTTPTimeoutAsInvalid(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	q := &fakeQueries{
		reloaded: listener,
		quotas:   db.GetEffectiveTenantQuotasRow{MaxScriptSourceBytes: -1, MaxScriptRevisionsPerListener: -1},
		next:     1,
		fakeResolverQueries: fakeResolverQueries{
			endpoint: db.WebhookEndpoint{WebhookRef: "hook", IsActive: true},
		},
	}
	source := `local deps = { endpoint = { "hook" } }
function handle(mail, corbie)
  corbie.http{ ref = "hook", timeout_ms = 900 }
end`

	_, err := createInTx(context.Background(), q, draft{engine: engine, tenantID: listener.TenantID, listener: listener, source: source})
	require.NoError(t, err)
	require.NotNil(t, q.created)
	assert.Nil(t, q.created.Bytecode, "an oversized literal timeout makes the draft unpublishable")
	assert.Contains(t, string(q.created.Validation), "maximum is 800")
}

// The save resolves every declared dependency and stores the manifest with the revision.
func TestCreateResolvesAndStoresTheManifest(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	poolID := "0190b5b4-0000-7000-8000-000000000001"
	q := &fakeQueries{
		reloaded: listener,
		quotas:   db.GetEffectiveTenantQuotasRow{MaxScriptSourceBytes: -1, MaxScriptRevisionsPerListener: -1},
		next:     1,
		fakeResolverQueries: fakeResolverQueries{
			relay: db.SmtpRelay{RelayRef: "hub", IsActive: pointer(true)},
			lease: db.GetDedicatedIPLeaseByRefRow{Ref: "vip", StreamType: "transactional", PoolID: mustUUID(t, poolID)},
		},
	}
	source := `local deps = { relay = { "hub" }, pool = { "vip" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "hub", pool = "vip" }
end`

	_, err := createInTx(context.Background(), q, draft{engine: engine, tenantID: listener.TenantID, listener: listener, source: source})
	require.NoError(t, err)
	require.NotNil(t, q.created)
	var manifest policy.Dependencies
	require.NoError(t, json.Unmarshal(q.created.Dependencies, &manifest))
	assert.Equal(t, []string{"hub"}, manifest.Names[policy.DepRelay])
	assert.Equal(t, []string{"vip"}, manifest.Names[policy.DepPool])
	assert.Equal(t, poolID, manifest.PoolIDs["vip"])
}

func TestCreateRefusesAnInactiveDependency(t *testing.T) {
	engine := newEngine(t)
	listener := testListener(mailfacts.ListenerMTA)
	q := &fakeQueries{
		reloaded: listener,
		quotas:   db.GetEffectiveTenantQuotasRow{MaxScriptSourceBytes: -1, MaxScriptRevisionsPerListener: -1},
		next:     1,
		fakeResolverQueries: fakeResolverQueries{
			relay: db.SmtpRelay{RelayRef: "hub", IsActive: pointer(false)},
		},
	}
	source := `local deps = { relay = { "hub" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "hub" }
end`

	_, err := createInTx(context.Background(), q, draft{engine: engine, tenantID: listener.TenantID, listener: listener, source: source})
	require.NoError(t, err, "an author's dependency problem is a stored diagnostic, not a failed save")
	require.NotNil(t, q.created)
	assert.Nil(t, q.created.Bytecode)
	assert.Contains(t, string(q.created.Validation), `relay \"hub\" is inactive`)
}
