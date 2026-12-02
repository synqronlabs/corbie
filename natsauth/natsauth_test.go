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
	assert.Contains(t, serviceBlock("outcomes"), `$O.SPOOL.C.>`)
	assert.Contains(t, serviceBlock("rawmessage"), `$O.SPOOL.C.>`)
	assert.NotContains(t, serviceBlock("scheduler"), `$O.SPOOL.C.>`)
	assert.Contains(t, serviceBlock("scheduler"), `"$KV.EDGE_HOLDS.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$KV.EDGE_HOLDS.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$KV.EDGE_AGENTS.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$KV.SUPPRESSION.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$JS.API.STREAM.UPDATE.>"`)
	assert.Contains(t, serviceBlock("controlplane"), `"$JS.API.CONSUMER.CREATE.EDGE_REPORTS.controlplane-reports.edge.reports.>"`)
	assert.Contains(t, serviceBlock("archive"), `"$JS.API.CONSUMER.CREATE.S3_EGRESS.>"`)
	assert.Contains(t, serviceBlock("outcomes"), `"$JS.API.CONSUMER.CREATE.OUTCOMES.outcomes.outcomes.>"`)
}
