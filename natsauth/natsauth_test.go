// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natsauth

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/bus"
)

func testCredentials(t *testing.T) Credentials {
	t.Helper()
	c, err := NewCredentials()
	require.NoError(t, err)
	c.IssuerPublic = "A" + strings.Repeat("A", 55)
	c.XKeyPublic = "X" + strings.Repeat("A", 55)
	c.HubCallout = "hub-callout-password"
	c.HubIssuerPublic = "H" + strings.Repeat("A", 55)
	c.HubXKeyPublic = "Y" + strings.Repeat("A", 55)
	c.HubPlaceholderPublic = "U" + strings.Repeat("A", 55)
	return c
}

func TestNewCredentialsGivesEveryServiceADistinctPassword(t *testing.T) {
	c, err := NewCredentials()
	require.NoError(t, err)
	seen := map[string]string{}
	for _, name := range ServiceNames() {
		password := c.Services[name]
		require.NotEmpty(t, password, name)
		require.NotContains(t, seen, password, "password reused by %s", name)
		seen[password] = name
	}
	for name, password := range map[string]string{
		"client tier": c.ClientTier, "bootstrap tier": c.BootstrapTier,
		"control-plane tier": c.ControlPlaneTier, "auth callout": c.AuthCallout,
	} {
		require.NotEmpty(t, password, name)
		require.NotContains(t, seen, password, "password reused by %s", name)
		seen[password] = name
	}
}

func TestRenderHubHasEveryServiceAndTheLeafnodeUser(t *testing.T) {
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	var out bytes.Buffer
	require.NoError(t, RenderHub(&out, profile, testCredentials(t)))
	config := out.String()

	for _, name := range ServiceNames() {
		assert.Equal(t, 1, strings.Count(config, `user: "`+name+`"`), name)
	}
	assert.Equal(t, 1, strings.Count(config, `user: "nats-client-tier"`))
	assert.Contains(t, config, `allowed_connection_types: ["LEAFNODE"]`)
	assert.Contains(t, config, `"$JS.API.STREAM.CREATE.S3_EGRESS"`)
	assert.Contains(t, config, `"$JS.API.STREAM.CREATE.OUTCOMES"`)
	assert.Contains(t, config, `"$JS.API.STREAM.CREATE.KV_EDGE_HOLDS"`)
	assert.Contains(t, config, `"$JS.API.STREAM.CREATE.OBJ_SPOOL"`)
	assert.Contains(t, config, `"$O.SPOOL.C.>"`, "the accept path writes the spool")
	assert.NotContains(t, config, "abuse-control", "cloud identities are not core users")
}

func TestRenderClientCarriesTheCalloutAndTheLeafnodeRemote(t *testing.T) {
	c := testCredentials(t)
	var out bytes.Buffer
	require.NoError(t, RenderClient(&out, c, "nats", "/etc/nats-ca-cert/ca.crt"))
	config := out.String()

	assert.Contains(t, config, `accounts {`)
	assert.Contains(t, config, `AUTH:`)
	assert.Contains(t, config, `CLIENT:`)
	assert.Contains(t, config, `user: "nats-auth-callout"`)
	assert.Contains(t, config, `issuer: "`+c.IssuerPublic+`"`)
	assert.Contains(t, config, `xkey: "`+c.XKeyPublic+`"`)
	assert.Contains(t, config, `nats://nats-client-tier:`+c.ClientTier+`@nats:7422`)
	assert.Contains(t, config, `ca_file: "/etc/nats-ca-cert/ca.crt"`)
	assert.Contains(t, config, `"$JS.API.CONSUMER.CREATE.CLIENT_NOTIFY.*.tenant.*.listener.*.events.>`)
}

func TestControlPlaneCanAnswerEdgeRelayCredentialRequests(t *testing.T) {
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	publish, subscribe, ok := ServicePermissions("controlplane", profile)
	require.True(t, ok)

	assert.Contains(t, publish, InboxPrefix+"edge.>", "the relay credential broker replies to the edge agent's inbox")
	assert.NotContains(t, publish, "_INBOX.>", "the grant is scoped to edge agents' inboxes")
	assert.Contains(t, subscribe, bus.RelayCredentialsSubjectWildcard)
}

func TestRenderRefusesIncompleteMaterial(t *testing.T) {
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	var out bytes.Buffer
	c := testCredentials(t)
	delete(c.Services, "mta")
	require.Error(t, RenderHub(&out, profile, c))

	c = testCredentials(t)
	c.IssuerPublic = ""
	require.Error(t, RenderClient(&out, c, "nats", "/ca.crt"))
}

func TestEverySpoolWriterAndReaderIsAccountedFor(t *testing.T) {
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	c := testCredentials(t)
	var out bytes.Buffer
	require.NoError(t, RenderHub(&out, profile, c))
	config := out.String()

	// Each service block is separated by the next user entry.
	serviceBlock := func(name string) string {
		start := strings.Index(config, `user: "`+name+`"`)
		require.GreaterOrEqual(t, start, 0)
		end := strings.Index(config[start+1:], `user: "`)
		if end < 0 {
			return config[start:]
		}
		return config[start : start+1+end]
	}
	assert.Contains(t, serviceBlock("mta"), `$O.SPOOL.C.>`)
	assert.Contains(t, serviceBlock("submission"), `$O.SPOOL.C.>`)
	assert.Contains(t, serviceBlock("archive"), `$O.SPOOL.C.>`)
	assert.Contains(t, serviceBlock("archive"), `"$JS.API.STREAM.MSG.GET.OBJ_SPOOL"`)
	assert.Contains(t, serviceBlock("outcomes"), `$O.SPOOL.C.>`)
	assert.Contains(t, serviceBlock("outcomes"), `"$JS.API.STREAM.MSG.GET.OBJ_SPOOL"`)
	assert.Contains(t, serviceBlock("rawmessage"), `$O.SPOOL.C.>`)
	assert.Contains(t, serviceBlock("rawmessage"), `"$JS.API.STREAM.MSG.GET.OBJ_SPOOL"`)
	assert.NotContains(t, serviceBlock("scheduler"), `$O.SPOOL.C.>`)
	assert.Contains(t, serviceBlock("scheduler"), `"$KV.EDGE_HOLDS.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$KV.EDGE_HOLDS.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$KV.EDGE_AGENTS.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$KV.SUPPRESSION.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$JS.API.STREAM.UPDATE.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$JS.API.CONSUMER.CREATE.EDGE_REPORTS.controlplane-reports.edge.reports.>"`)
	assert.Contains(t, serviceBlock("archive"), `"$JS.API.CONSUMER.CREATE.S3_EGRESS.>"`)
	assert.Contains(t, serviceBlock("outcomes"), `"$JS.API.CONSUMER.CREATE.OUTCOMES.outcomes.outcomes.>"`)

	// The webhooks service reads and acknowledges the notification consumers the control plane
	// creates, and can neither create nor delete one nor read anything else.
	webhooks := serviceBlock("webhooks")
	assert.Contains(t, webhooks, `"$JS.API.CONSUMER.MSG.NEXT.CLIENT_NOTIFY.*"`)
	assert.Contains(t, webhooks, `"$JS.ACK.CLIENT_NOTIFY.>"`)
	assert.NotContains(t, webhooks, `CONSUMER.CREATE`)
	assert.NotContains(t, webhooks, `CONSUMER.DELETE`)
	assert.NotContains(t, webhooks, `$O.SPOOL`)
	assert.NotContains(t, webhooks, `"tenant.`)
}

func testServiceUser() ServiceUser {
	return ServiceUser{Name: "worker-x", Publish: KVWriteGrant(bus.EdgeHoldsBucket)}
}

func TestAnAddedServiceUserIsRenderedWithItsGrantsAndInbox(t *testing.T) {
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	extra := testServiceUser()
	c, err := NewCredentials(extra)
	require.NoError(t, err)
	require.NotEmpty(t, c.Services[extra.Name])
	c.HubCallout = "hub-callout-password"
	c.HubIssuerPublic = "H" + strings.Repeat("A", 55)
	c.HubXKeyPublic = "Y" + strings.Repeat("A", 55)
	c.HubPlaceholderPublic = "U" + strings.Repeat("A", 55)

	var out bytes.Buffer
	require.NoError(t, RenderHub(&out, profile, c, extra))
	config := out.String()
	start := strings.Index(config, `user: "worker-x"`)
	require.GreaterOrEqual(t, start, 0)
	block := config[start : start+strings.Index(config[start:], "} }")]
	assert.Contains(t, block, `"$KV.EDGE_HOLDS.>"`)
	assert.Contains(t, block, `subscribe: { allow: ["_INBOX.corbie.worker-x.>"]`)
	_, authUsers, found := strings.Cut(config, "auth_users:")
	require.True(t, found)
	authUsers, _, _ = strings.Cut(authUsers, "\n")
	assert.Contains(t, authUsers, `"worker-x"`, "an added user is exempt from the callout")
}

func TestRenderHubRefusesAnAddedUserWithoutAPassword(t *testing.T) {
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	var out bytes.Buffer
	require.Error(t, RenderHub(&out, profile, testCredentials(t), testServiceUser()))
}

func TestFillPasswordsKeepsExistingAndAddsMissing(t *testing.T) {
	c := testCredentials(t)
	mta := c.Services["mta"]
	require.NoError(t, FillPasswords(&c, testServiceUser()))
	assert.Equal(t, mta, c.Services["mta"])
	assert.NotEmpty(t, c.Services["worker-x"])
}

func TestValidateServiceUsersRefusesUnsafeUsers(t *testing.T) {
	require.NoError(t, ValidateServiceUsers([]ServiceUser{testServiceUser()}))
	for name, users := range map[string][]ServiceUser{
		"core name":      {{Name: "mta", Publish: []string{"a"}}},
		"static name":    {{Name: "nats-client-tier", Publish: []string{"a"}}},
		"duplicate":      {testServiceUser(), testServiceUser()},
		"bad name":       {{Name: "Worker X", Publish: []string{"a"}}},
		"no grants":      {{Name: "worker-y"}},
		"empty subject":  {{Name: "worker-y", Publish: []string{" "}}},
		"spaced subject": {{Name: "worker-y", Publish: []string{"a b"}}},
	} {
		assert.Error(t, ValidateServiceUsers(users), name)
	}
}
