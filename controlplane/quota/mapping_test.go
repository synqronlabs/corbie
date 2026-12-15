// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"encoding/json"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api/gen"
	db "corbie.sh/store/postgres/gen"
)

func TestOverLimitUsesScopedHighWatermarks(t *testing.T) {
	effective := db.GetEffectiveTenantQuotasRow{
		MaxListenerCredentialsPerListener:  3,
		MaxScriptRevisionsPerListener:      10,
		MaxWebhookSubscriptionsPerListener: 2,
		MaxRecipientSetMembersPerSet:       100,
	}
	usage := db.GetTenantQuotaUsageRow{
		ListenerCredentialsPerListener:  mustListenerUsage(t, 5, uuid.New(), "Transactional submission"),
		ScriptRevisionsPerListener:      mustListenerUsage(t, 4, uuid.New(), "Transactional submission"),
		WebhookSubscriptionsPerListener: mustListenerUsage(t, 3, uuid.New(), "Transactional submission"),
		RecipientSetMembersPerSet:       mustSetUsage(t, 150, uuid.New(), "priority-recipients", nil),
	}

	out := overLimit(effective, usage)

	assert.True(t, out["max_listener_credentials_per_listener"])
	assert.False(t, out["max_script_revisions_per_listener"])
	assert.True(t, out["max_webhook_subscriptions_per_listener"])
	assert.True(t, out["max_recipient_set_members_per_set"])
}

func TestOverLimitTreatsAbsentScopesAsZero(t *testing.T) {
	effective := db.GetEffectiveTenantQuotasRow{
		MaxListenerCredentialsPerListener:  3,
		MaxScriptRevisionsPerListener:      10,
		MaxWebhookSubscriptionsPerListener: 2,
		MaxRecipientSetMembersPerSet:       100,
	}

	out := overLimit(effective, db.GetTenantQuotaUsageRow{})

	assert.False(t, out["max_listener_credentials_per_listener"])
	assert.False(t, out["max_script_revisions_per_listener"])
	assert.False(t, out["max_webhook_subscriptions_per_listener"])
	assert.False(t, out["max_recipient_set_members_per_set"])
}

func TestOverLimitSkipsUnlimited(t *testing.T) {
	out := overLimit(db.GetEffectiveTenantQuotasRow{
		MaxDomains:                   -1,
		MaxRecipientSetMembersPerSet: 10,
	}, db.GetTenantQuotaUsageRow{Domains: 1000, RecipientSetMembersPerSet: mustSetUsage(t, 10, uuid.New(), "full", nil)})

	_, present := out["max_domains"]
	assert.False(t, present)
	assert.False(t, out["max_recipient_set_members_per_set"], "usage at the limit is not over it")
}

func TestToUsageAPIMapsScopedHighWatermarks(t *testing.T) {
	listenerID := uuid.New()
	setID := uuid.New()
	row := db.GetTenantQuotaUsageRow{
		ListenerCredentialsPerListener: mustListenerUsage(t, 2, listenerID, "Inbound support"),
		RecipientSetMembersPerSet:      mustSetUsage(t, 42, setID, "vip-list", nil),
	}

	response := toUsageAPI(row)

	credentialScope, ok := response.ListenerCredentialsPerListener.Get()
	require.True(t, ok)
	assert.EqualValues(t, 2, credentialScope.Usage)
	assert.Equal(t, listenerID, credentialScope.ListenerID)
	assert.Equal(t, "Inbound support", credentialScope.ListenerDisplayName)

	setScope, ok := response.RecipientSetMembersPerSet.Get()
	require.True(t, ok)
	assert.EqualValues(t, 42, setScope.Usage)
	assert.Equal(t, setID, setScope.RecipientSetID)
	assert.Equal(t, "vip-list", setScope.SetRef)

	_, ok = response.ScriptRevisionsPerListener.Get()
	assert.False(t, ok)
}

func TestQuotaValuesFromPatchPreservesUnsetAndExplicitValues(t *testing.T) {
	values := quotaValuesFromPatchAPI(limitPatch{MaxDomains: int32p(-1)})

	domains, ok := values.MaxDomains.Get()
	require.True(t, ok)
	assert.EqualValues(t, -1, domains)
	assert.False(t, values.MaxSubmissionListeners.IsSet())
}

func TestQuotaValuesAPIIncludesEveryStoredLimit(t *testing.T) {
	values := quotaValuesAPI(defaultLimits())

	for name, opt := range map[string]interface{ IsSet() bool }{
		"max_domains":                      values.MaxDomains,
		"max_listener_credentials":         values.MaxListenerCredentials,
		"max_script_source_bytes":          values.MaxScriptSourceBytes,
		"submission_base_recipient_rate":   values.SubmissionBaseRecipientRatePerMinute,
		"reputation_recovery_target_score": values.ReputationRecoveryTargetScore,
	} {
		assert.True(t, opt.IsSet(), "%s must be set", name)
	}
}

func TestToEffectiveAPIMapsStoredLimits(t *testing.T) {
	response := toEffectiveAPI(db.GetEffectiveTenantQuotasRow{
		ProfileID: uuid.New(), ProfileRef: "standard", ProfileDisplayName: "Standard", ProfileIsActive: true,
		MaxDomains: -1,
	})

	domains, ok := response.MaxDomains.Get()
	require.True(t, ok)
	assert.EqualValues(t, -1, domains)
}

func TestOverridesFromAPITakesTheSpamScanSettingOut(t *testing.T) {
	values := gen.QuotaValues{MtaRspamdScanningEnabled: gen.NewOptBool(false), MaxDomains: gen.NewOptQuotaLimitInt32(3)}
	patch, spamScan, err := overridesFromAPI(values)
	require.NoError(t, err)
	require.NotNil(t, spamScan)
	assert.False(t, *spamScan)
	require.NotNil(t, patch.MaxDomains)

	_, err = limitsFromAPI(values)
	require.ErrorContains(t, err, "per-workspace setting", "a profile cannot hold it")
}

func TestOverridesAPIReportsTheSpamScanSetting(t *testing.T) {
	assert.False(t, toOverridesAPI(Overrides{}).Overrides.MtaRspamdScanningEnabled.IsSet())
	enabled, ok := toOverridesAPI(Overrides{InboundSpamScan: new(true)}).Overrides.MtaRspamdScanningEnabled.Get()
	require.True(t, ok)
	assert.True(t, enabled)
}

func mustListenerUsage(t *testing.T, usage int64, listenerID uuid.UUID, displayName string) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"usage":                 usage,
		"listener_id":           listenerID.String(),
		"listener_display_name": displayName,
	})
	require.NoError(t, err)
	return raw
}

func mustSetUsage(t *testing.T, usage int64, setID uuid.UUID, setRef string, displayName *string) []byte {
	t.Helper()
	payload := map[string]any{
		"usage":            usage,
		"recipient_set_id": setID.String(),
		"set_ref":          setRef,
	}
	if displayName != nil {
		payload["display_name"] = *displayName
	}
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	return raw
}
