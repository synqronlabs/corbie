// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
)

func int32p(value int32) *int32       { return &value }
func int64p(value int64) *int64       { return &value }
func float64p(value float64) *float64 { return &value }

func TestValidatePatchAcceptsLimitBoundaries(t *testing.T) {
	cases := map[string]limitPatch{
		"empty": {},
		"unlimited counts": {
			MaxSubmissionListeners: int32p(-1), MaxMtaListeners: int32p(-1),
			MaxDomains: int32p(-1), MaxInboundRoutes: int32p(-1),
			MaxListenerCredentials: int32p(-1), MaxListenerCredentialsPerListener: int32p(-1), MaxWebhookSubscriptionsPerListener: int32p(-1),
			MaxSmtpRelays: int32p(-1), MaxStorageIntegrations: int32p(-1),
			MaxHTTPEndpoints: int32p(-1), MaxAutoReplyTemplates: int32p(-1),
			MaxManualTenantSuppressions: int32p(-1), MaxRecipientSets: int32p(-1),
			MaxRecipientSetMembers: int32p(-1), MaxRecipientSetMembersPerSet: int32p(-1),
			MaxDedicatedIpLeases: int32p(-1), MaxDedicatedIpAddresses: int32p(-1),
		},
		"script source at the sandbox cap": {
			MaxScriptSourceBytes: int32p(maxScriptSourceBytes),
		},
		"script revisions unlimited or two": {
			MaxScriptRevisionsPerListener: int32p(-1),
		},
		"rate boundaries": {
			SubmissionBaseRecipientRatePerMinute: float64p(0.001),
			SubmissionBurst:                      int32p(1),
			SubmissionMaxConcurrency:             int32p(1),
			SubmissionMinRateMultiplier:          float64p(0),
			MtaMessageRatePerMinute:              float64p(0.001),
			MtaRecipientRatePerMinute:            float64p(0.001),
			MtaTaskRatePerMinute:                 float64p(0.001),
			MtaBurst:                             int32p(1),
			MtaMaxConcurrency:                    int32p(1),
		},
		"reputation boundaries": {
			ReputationRecoveryTargetScore:        int32p(100),
			ReputationSpamComplaintWeight:        int32p(0),
			ReputationPolicyViolationWeight:      int32p(0),
			ReputationHardBounceWeight:           int32p(0),
			ReputationUnsubscribeWeight:          int32p(0),
			ReputationNegativeStreakBonusCap:     int32p(0),
			ReputationUnsubscribeWindowSeconds:   int64p(1),
			ReputationUnsubscribeThreshold:       int64p(0),
			ReputationRecoveryQuietPeriodSeconds: int64p(0),
			ReputationRecoverySuccessesPerPoint:  int64p(1),
		},
	}
	for name, patch := range cases {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, validatePatch(patch))
		})
	}
}

func TestValidatePatchRejectsOutOfBounds(t *testing.T) {
	cases := map[string]limitPatch{
		"count below unlimited":                 {MaxDomains: int32p(-2)},
		"script source zero":                    {MaxScriptSourceBytes: int32p(0)},
		"script source unlimited":               {MaxScriptSourceBytes: int32p(-1)},
		"script source over sandbox":            {MaxScriptSourceBytes: int32p(maxScriptSourceBytes + 1)},
		"webhook subscriptions below unlimited": {MaxWebhookSubscriptionsPerListener: int32p(-2)},
		"revision below two":                    {MaxScriptRevisionsPerListener: int32p(1)},
		"submission burst zero":                 {SubmissionBurst: int32p(0)},
		"submission concurrency zero":           {SubmissionMaxConcurrency: int32p(0)},
		"submission base rate zero":             {SubmissionBaseRecipientRatePerMinute: float64p(0)},
		"submission multiplier below zero":      {SubmissionMinRateMultiplier: float64p(-0.1)},
		"submission multiplier above one":       {SubmissionMinRateMultiplier: float64p(1.1)},
		"mta message rate zero":                 {MtaMessageRatePerMinute: float64p(0)},
		"mta burst zero":                        {MtaBurst: int32p(0)},
		"reputation target below zero":          {ReputationRecoveryTargetScore: int32p(-1)},
		"reputation target above one hundred":   {ReputationRecoveryTargetScore: int32p(101)},
		"reputation weight negative":            {ReputationSpamComplaintWeight: int32p(-1)},
		"unsubscribe window zero":               {ReputationUnsubscribeWindowSeconds: int64p(0)},
		"unsubscribe threshold negative":        {ReputationUnsubscribeThreshold: int64p(-1)},
		"quiet period negative":                 {ReputationRecoveryQuietPeriodSeconds: int64p(-1)},
		"successes per point zero":              {ReputationRecoverySuccessesPerPoint: int64p(0)},
	}
	for name, patch := range cases {
		t.Run(name, func(t *testing.T) {
			err := validatePatch(patch)
			var invalid *api.ValidationError
			require.ErrorAs(t, err, &invalid)
		})
	}
}

func TestDefaultLimitsMirrorSchemaDefaults(t *testing.T) {
	defaults := defaultLimits()
	assert.EqualValues(t, maxScriptSourceBytes, defaults.MaxScriptSourceBytes)
	assert.EqualValues(t, 50, defaults.MaxScriptRevisionsPerListener)
	assert.EqualValues(t, 10, defaults.MaxWebhookSubscriptionsPerListener)
	assert.EqualValues(t, 25, defaults.MaxRecipientSets)
	assert.EqualValues(t, 10000, defaults.MaxRecipientSetMembers)
	assert.EqualValues(t, 5000, defaults.MaxRecipientSetMembersPerSet)
	assert.EqualValues(t, -1, defaults.MaxDomains)
	assert.EqualValues(t, 6000, defaults.SubmissionBaseRecipientRatePerMinute)
	assert.Equal(t, 0.05, defaults.SubmissionMinRateMultiplier)
	assert.EqualValues(t, 100, defaults.ReputationRecoveryTargetScore)
}

func TestApplyPatchLeavesUnsetFieldsAlone(t *testing.T) {
	values := defaultLimits()
	patched := applyPatch(values, limitPatch{MaxDomains: int32p(5), SubmissionBurst: int32p(10)})

	assert.EqualValues(t, 5, patched.MaxDomains)
	assert.EqualValues(t, 10, patched.SubmissionBurst)
	assert.Equal(t, values.MaxMtaListeners, patched.MaxMtaListeners)
	assert.Equal(t, values.MtaBurst, patched.MtaBurst)
	assert.Equal(t, values.ReputationRecoveryTargetScore, patched.ReputationRecoveryTargetScore)
}

func TestApplyPatchKeepsExplicitUnlimited(t *testing.T) {
	patched := applyPatch(defaultLimits(), limitPatch{MaxDomains: int32p(-1)})

	assert.EqualValues(t, -1, patched.MaxDomains)
}

func TestLimitsFromAPIRoundTripsExplicitValues(t *testing.T) {
	patch, err := limitsFromAPI(gen.QuotaValues{MaxDomains: optLimit(-1)})
	require.NoError(t, err)

	require.NotNil(t, patch.MaxDomains)
	assert.EqualValues(t, -1, *patch.MaxDomains)
	assert.Nil(t, patch.MaxSubmissionListeners)

	err = validatePatch(patch)
	require.NoError(t, err)
}

func TestLimitsFromAPIRejectsRemovedFields(t *testing.T) {
	values := gen.QuotaValues{MaxDomains: optLimit(1), MtaRspamdScanningEnabled: gen.NewOptBool(true)}

	_, err := limitsFromAPI(values)
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
	assert.Contains(t, err.Error(), "mta_rspamd_scanning_enabled")
}

func TestIsCheckViolation(t *testing.T) {
	err := &pgconn.PgError{Code: "23514", ConstraintName: "limit_profile_default_must_be_active"}
	assert.True(t, isCheckViolation(err, "limit_profile_default_must_be_active"))
	assert.False(t, isCheckViolation(err, "another_constraint"))
	assert.True(t, isCheckViolation(err, anyConstraint))
	assert.NotErrorIs(t, err, api.ErrInvalidPageToken)
}
