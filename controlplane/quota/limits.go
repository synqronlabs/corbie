// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package quota

import (
	"uuid"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

// The bounds the schema enforces on a limit value.
const (
	unlimited = -1
	// maxScriptSourceBytes is the compiled routing sandbox cap. The schema does not accept -1
	// here, so the field has a real ceiling rather than unlimited.
	maxScriptSourceBytes = 131072
	minScriptRevisions   = 2
)

// limits are the limit values this resource reads and writes. They mirror the columns of
// limit_profile_limits and tenant_limit_overrides. The contract still names identity-provider,
// Rspamd, and abuse fields that the core schema no longer stores; those are not represented here.
type limits struct {
	MaxSubmissionListeners               int32
	MaxMtaListeners                      int32
	MaxDomains                           int32
	MaxInboundRoutes                     int32
	MaxListenerCredentials               int32
	MaxListenerCredentialsPerListener    int32
	MaxScriptSourceBytes                 int32
	MaxScriptRevisionsPerListener        int32
	MaxWebhookSubscriptionsPerListener   int32
	MaxSmtpRelays                        int32
	MaxStorageIntegrations               int32
	MaxHTTPEndpoints                     int32
	MaxAutoReplyTemplates                int32
	MaxManualTenantSuppressions          int32
	MaxRecipientSets                     int32
	MaxRecipientSetMembers               int32
	MaxRecipientSetMembersPerSet         int32
	MaxDedicatedIpLeases                 int32
	MaxDedicatedIpAddresses              int32
	SubmissionBaseRecipientRatePerMinute float64
	SubmissionBurst                      int32
	SubmissionMaxConcurrency             int32
	SubmissionMinRateMultiplier          float64
	MtaMessageRatePerMinute              float64
	MtaRecipientRatePerMinute            float64
	MtaTaskRatePerMinute                 float64
	MtaBurst                             int32
	MtaMaxConcurrency                    int32
	ReputationRecoveryTargetScore        int32
	ReputationSpamComplaintWeight        int32
	ReputationPolicyViolationWeight      int32
	ReputationHardBounceWeight           int32
	ReputationUnsubscribeWeight          int32
	ReputationNegativeStreakBonusCap     int32
	ReputationUnsubscribeWindowSeconds   int64
	ReputationUnsubscribeThreshold       int64
	ReputationRecoveryQuietPeriodSeconds int64
	ReputationRecoverySuccessesPerPoint  int64
}

// limitPatch is a partial set of limits: a nil field leaves the current value alone.
type limitPatch struct {
	MaxSubmissionListeners               *int32
	MaxMtaListeners                      *int32
	MaxDomains                           *int32
	MaxInboundRoutes                     *int32
	MaxListenerCredentials               *int32
	MaxListenerCredentialsPerListener    *int32
	MaxScriptSourceBytes                 *int32
	MaxScriptRevisionsPerListener        *int32
	MaxWebhookSubscriptionsPerListener   *int32
	MaxSmtpRelays                        *int32
	MaxStorageIntegrations               *int32
	MaxHTTPEndpoints                     *int32
	MaxAutoReplyTemplates                *int32
	MaxManualTenantSuppressions          *int32
	MaxRecipientSets                     *int32
	MaxRecipientSetMembers               *int32
	MaxRecipientSetMembersPerSet         *int32
	MaxDedicatedIpLeases                 *int32
	MaxDedicatedIpAddresses              *int32
	SubmissionBaseRecipientRatePerMinute *float64
	SubmissionBurst                      *int32
	SubmissionMaxConcurrency             *int32
	SubmissionMinRateMultiplier          *float64
	MtaMessageRatePerMinute              *float64
	MtaRecipientRatePerMinute            *float64
	MtaTaskRatePerMinute                 *float64
	MtaBurst                             *int32
	MtaMaxConcurrency                    *int32
	ReputationRecoveryTargetScore        *int32
	ReputationSpamComplaintWeight        *int32
	ReputationPolicyViolationWeight      *int32
	ReputationHardBounceWeight           *int32
	ReputationUnsubscribeWeight          *int32
	ReputationNegativeStreakBonusCap     *int32
	ReputationUnsubscribeWindowSeconds   *int64
	ReputationUnsubscribeThreshold       *int64
	ReputationRecoveryQuietPeriodSeconds *int64
	ReputationRecoverySuccessesPerPoint  *int64
}

// defaultLimits are a new profile's values when the request names none. They mirror the defaults
// on limit_profile_limits in the core baseline.
func defaultLimits() limits {
	return limits{
		MaxSubmissionListeners:               unlimited,
		MaxMtaListeners:                      unlimited,
		MaxDomains:                           unlimited,
		MaxInboundRoutes:                     unlimited,
		MaxListenerCredentials:               unlimited,
		MaxListenerCredentialsPerListener:    unlimited,
		MaxScriptSourceBytes:                 maxScriptSourceBytes,
		MaxScriptRevisionsPerListener:        50,
		MaxWebhookSubscriptionsPerListener:   10,
		MaxSmtpRelays:                        unlimited,
		MaxStorageIntegrations:               unlimited,
		MaxHTTPEndpoints:                     unlimited,
		MaxAutoReplyTemplates:                unlimited,
		MaxManualTenantSuppressions:          unlimited,
		MaxRecipientSets:                     25,
		MaxRecipientSetMembers:               10000,
		MaxRecipientSetMembersPerSet:         5000,
		MaxDedicatedIpLeases:                 unlimited,
		MaxDedicatedIpAddresses:              unlimited,
		SubmissionBaseRecipientRatePerMinute: 6000,
		SubmissionBurst:                      200,
		SubmissionMaxConcurrency:             50,
		SubmissionMinRateMultiplier:          0.05,
		MtaMessageRatePerMinute:              600,
		MtaRecipientRatePerMinute:            6000,
		MtaTaskRatePerMinute:                 6000,
		MtaBurst:                             200,
		MtaMaxConcurrency:                    50,
		ReputationRecoveryTargetScore:        100,
		ReputationSpamComplaintWeight:        10,
		ReputationPolicyViolationWeight:      6,
		ReputationHardBounceWeight:           3,
		ReputationUnsubscribeWeight:          1,
		ReputationNegativeStreakBonusCap:     5,
		ReputationUnsubscribeWindowSeconds:   86400,
		ReputationUnsubscribeThreshold:       5,
		ReputationRecoveryQuietPeriodSeconds: 86400,
		ReputationRecoverySuccessesPerPoint:  100,
	}
}

// limitsFromProfileRow copies a profile-with-limits row.
func limitsFromProfileRow(row db.GetLimitProfileWithLimitsByRefRow) limits {
	return limits{
		MaxSubmissionListeners: row.MaxSubmissionListeners, MaxMtaListeners: row.MaxMtaListeners,
		MaxDomains: row.MaxDomains, MaxInboundRoutes: row.MaxInboundRoutes,
		MaxListenerCredentials:               row.MaxListenerCredentials,
		MaxListenerCredentialsPerListener:    row.MaxListenerCredentialsPerListener,
		MaxScriptSourceBytes:                 row.MaxScriptSourceBytes,
		MaxScriptRevisionsPerListener:        row.MaxScriptRevisionsPerListener,
		MaxWebhookSubscriptionsPerListener:   row.MaxWebhookSubscriptionsPerListener,
		MaxSmtpRelays:                        row.MaxSmtpRelays,
		MaxStorageIntegrations:               row.MaxStorageIntegrations,
		MaxHTTPEndpoints:                     row.MaxHTTPEndpoints,
		MaxAutoReplyTemplates:                row.MaxAutoReplyTemplates,
		MaxManualTenantSuppressions:          row.MaxManualTenantSuppressions,
		MaxRecipientSets:                     row.MaxRecipientSets,
		MaxRecipientSetMembers:               row.MaxRecipientSetMembers,
		MaxRecipientSetMembersPerSet:         row.MaxRecipientSetMembersPerSet,
		MaxDedicatedIpLeases:                 row.MaxDedicatedIpLeases,
		MaxDedicatedIpAddresses:              row.MaxDedicatedIpAddresses,
		SubmissionBaseRecipientRatePerMinute: row.SubmissionBaseRecipientRatePerMinute,
		SubmissionBurst:                      row.SubmissionBurst,
		SubmissionMaxConcurrency:             row.SubmissionMaxConcurrency,
		SubmissionMinRateMultiplier:          row.SubmissionMinRateMultiplier,
		MtaMessageRatePerMinute:              row.MtaMessageRatePerMinute,
		MtaRecipientRatePerMinute:            row.MtaRecipientRatePerMinute,
		MtaTaskRatePerMinute:                 row.MtaTaskRatePerMinute,
		MtaBurst:                             row.MtaBurst,
		MtaMaxConcurrency:                    row.MtaMaxConcurrency,
		ReputationRecoveryTargetScore:        row.ReputationRecoveryTargetScore,
		ReputationSpamComplaintWeight:        row.ReputationSpamComplaintWeight,
		ReputationPolicyViolationWeight:      row.ReputationPolicyViolationWeight,
		ReputationHardBounceWeight:           row.ReputationHardBounceWeight,
		ReputationUnsubscribeWeight:          row.ReputationUnsubscribeWeight,
		ReputationNegativeStreakBonusCap:     row.ReputationNegativeStreakBonusCap,
		ReputationUnsubscribeWindowSeconds:   row.ReputationUnsubscribeWindowSeconds,
		ReputationUnsubscribeThreshold:       row.ReputationUnsubscribeThreshold,
		ReputationRecoveryQuietPeriodSeconds: row.ReputationRecoveryQuietPeriodSeconds,
		ReputationRecoverySuccessesPerPoint:  row.ReputationRecoverySuccessesPerPoint,
	}
}

// limitsFromListRow copies a listed profile row.
func limitsFromListRow(row db.ListLimitProfilesRow) limits {
	return limits{
		MaxSubmissionListeners: row.MaxSubmissionListeners, MaxMtaListeners: row.MaxMtaListeners,
		MaxDomains: row.MaxDomains, MaxInboundRoutes: row.MaxInboundRoutes,
		MaxListenerCredentials:               row.MaxListenerCredentials,
		MaxListenerCredentialsPerListener:    row.MaxListenerCredentialsPerListener,
		MaxScriptSourceBytes:                 row.MaxScriptSourceBytes,
		MaxScriptRevisionsPerListener:        row.MaxScriptRevisionsPerListener,
		MaxWebhookSubscriptionsPerListener:   row.MaxWebhookSubscriptionsPerListener,
		MaxSmtpRelays:                        row.MaxSmtpRelays,
		MaxStorageIntegrations:               row.MaxStorageIntegrations,
		MaxHTTPEndpoints:                     row.MaxHTTPEndpoints,
		MaxAutoReplyTemplates:                row.MaxAutoReplyTemplates,
		MaxManualTenantSuppressions:          row.MaxManualTenantSuppressions,
		MaxRecipientSets:                     row.MaxRecipientSets,
		MaxRecipientSetMembers:               row.MaxRecipientSetMembers,
		MaxRecipientSetMembersPerSet:         row.MaxRecipientSetMembersPerSet,
		MaxDedicatedIpLeases:                 row.MaxDedicatedIpLeases,
		MaxDedicatedIpAddresses:              row.MaxDedicatedIpAddresses,
		SubmissionBaseRecipientRatePerMinute: row.SubmissionBaseRecipientRatePerMinute,
		SubmissionBurst:                      row.SubmissionBurst,
		SubmissionMaxConcurrency:             row.SubmissionMaxConcurrency,
		SubmissionMinRateMultiplier:          row.SubmissionMinRateMultiplier,
		MtaMessageRatePerMinute:              row.MtaMessageRatePerMinute,
		MtaRecipientRatePerMinute:            row.MtaRecipientRatePerMinute,
		MtaTaskRatePerMinute:                 row.MtaTaskRatePerMinute,
		MtaBurst:                             row.MtaBurst,
		MtaMaxConcurrency:                    row.MtaMaxConcurrency,
		ReputationRecoveryTargetScore:        row.ReputationRecoveryTargetScore,
		ReputationSpamComplaintWeight:        row.ReputationSpamComplaintWeight,
		ReputationPolicyViolationWeight:      row.ReputationPolicyViolationWeight,
		ReputationHardBounceWeight:           row.ReputationHardBounceWeight,
		ReputationUnsubscribeWeight:          row.ReputationUnsubscribeWeight,
		ReputationNegativeStreakBonusCap:     row.ReputationNegativeStreakBonusCap,
		ReputationUnsubscribeWindowSeconds:   row.ReputationUnsubscribeWindowSeconds,
		ReputationUnsubscribeThreshold:       row.ReputationUnsubscribeThreshold,
		ReputationRecoveryQuietPeriodSeconds: row.ReputationRecoveryQuietPeriodSeconds,
		ReputationRecoverySuccessesPerPoint:  row.ReputationRecoverySuccessesPerPoint,
	}
}

// profileLimitParams builds the upsert parameters for a profile's limits.
func profileLimitParams(profileID uuid.UUID, v limits) db.UpsertLimitProfileLimitsParams {
	return db.UpsertLimitProfileLimitsParams{
		ProfileID: profileID, MaxSubmissionListeners: v.MaxSubmissionListeners,
		MaxMtaListeners: v.MaxMtaListeners, MaxDomains: v.MaxDomains,
		MaxInboundRoutes: v.MaxInboundRoutes, MaxListenerCredentials: v.MaxListenerCredentials,
		MaxListenerCredentialsPerListener:    v.MaxListenerCredentialsPerListener,
		MaxScriptSourceBytes:                 v.MaxScriptSourceBytes,
		MaxScriptRevisionsPerListener:        v.MaxScriptRevisionsPerListener,
		MaxWebhookSubscriptionsPerListener:   v.MaxWebhookSubscriptionsPerListener,
		MaxSmtpRelays:                        v.MaxSmtpRelays,
		MaxStorageIntegrations:               v.MaxStorageIntegrations,
		MaxHTTPEndpoints:                     v.MaxHTTPEndpoints,
		MaxAutoReplyTemplates:                v.MaxAutoReplyTemplates,
		MaxManualTenantSuppressions:          v.MaxManualTenantSuppressions,
		MaxRecipientSets:                     v.MaxRecipientSets,
		MaxRecipientSetMembers:               v.MaxRecipientSetMembers,
		MaxRecipientSetMembersPerSet:         v.MaxRecipientSetMembersPerSet,
		MaxDedicatedIpLeases:                 v.MaxDedicatedIpLeases,
		MaxDedicatedIpAddresses:              v.MaxDedicatedIpAddresses,
		SubmissionBaseRecipientRatePerMinute: v.SubmissionBaseRecipientRatePerMinute,
		SubmissionBurst:                      v.SubmissionBurst,
		SubmissionMaxConcurrency:             v.SubmissionMaxConcurrency,
		SubmissionMinRateMultiplier:          v.SubmissionMinRateMultiplier,
		MtaMessageRatePerMinute:              v.MtaMessageRatePerMinute,
		MtaRecipientRatePerMinute:            v.MtaRecipientRatePerMinute,
		MtaTaskRatePerMinute:                 v.MtaTaskRatePerMinute,
		MtaBurst:                             v.MtaBurst,
		MtaMaxConcurrency:                    v.MtaMaxConcurrency,
		ReputationRecoveryTargetScore:        v.ReputationRecoveryTargetScore,
		ReputationSpamComplaintWeight:        v.ReputationSpamComplaintWeight,
		ReputationPolicyViolationWeight:      v.ReputationPolicyViolationWeight,
		ReputationHardBounceWeight:           v.ReputationHardBounceWeight,
		ReputationUnsubscribeWeight:          v.ReputationUnsubscribeWeight,
		ReputationNegativeStreakBonusCap:     v.ReputationNegativeStreakBonusCap,
		ReputationUnsubscribeWindowSeconds:   v.ReputationUnsubscribeWindowSeconds,
		ReputationUnsubscribeThreshold:       v.ReputationUnsubscribeThreshold,
		ReputationRecoveryQuietPeriodSeconds: v.ReputationRecoveryQuietPeriodSeconds,
		ReputationRecoverySuccessesPerPoint:  v.ReputationRecoverySuccessesPerPoint,
	}
}

// overrideParams builds the upsert parameters for a workspace's overrides.
func overrideParams(tenantID uuid.UUID, p limitPatch) db.UpsertTenantLimitOverridesParams {
	return db.UpsertTenantLimitOverridesParams{
		TenantID: tenantID, MaxSubmissionListeners: p.MaxSubmissionListeners,
		MaxMtaListeners: p.MaxMtaListeners, MaxDomains: p.MaxDomains,
		MaxInboundRoutes: p.MaxInboundRoutes, MaxListenerCredentials: p.MaxListenerCredentials,
		MaxListenerCredentialsPerListener:    p.MaxListenerCredentialsPerListener,
		MaxScriptSourceBytes:                 p.MaxScriptSourceBytes,
		MaxScriptRevisionsPerListener:        p.MaxScriptRevisionsPerListener,
		MaxWebhookSubscriptionsPerListener:   p.MaxWebhookSubscriptionsPerListener,
		MaxSmtpRelays:                        p.MaxSmtpRelays,
		MaxStorageIntegrations:               p.MaxStorageIntegrations,
		MaxHTTPEndpoints:                     p.MaxHTTPEndpoints,
		MaxAutoReplyTemplates:                p.MaxAutoReplyTemplates,
		MaxManualTenantSuppressions:          p.MaxManualTenantSuppressions,
		MaxRecipientSets:                     p.MaxRecipientSets,
		MaxRecipientSetMembers:               p.MaxRecipientSetMembers,
		MaxRecipientSetMembersPerSet:         p.MaxRecipientSetMembersPerSet,
		MaxDedicatedIpLeases:                 p.MaxDedicatedIpLeases,
		MaxDedicatedIpAddresses:              p.MaxDedicatedIpAddresses,
		SubmissionBaseRecipientRatePerMinute: p.SubmissionBaseRecipientRatePerMinute,
		SubmissionBurst:                      p.SubmissionBurst,
		SubmissionMaxConcurrency:             p.SubmissionMaxConcurrency,
		SubmissionMinRateMultiplier:          p.SubmissionMinRateMultiplier,
		MtaMessageRatePerMinute:              p.MtaMessageRatePerMinute,
		MtaRecipientRatePerMinute:            p.MtaRecipientRatePerMinute,
		MtaTaskRatePerMinute:                 p.MtaTaskRatePerMinute,
		MtaBurst:                             p.MtaBurst,
		MtaMaxConcurrency:                    p.MtaMaxConcurrency,
		ReputationRecoveryTargetScore:        p.ReputationRecoveryTargetScore,
		ReputationSpamComplaintWeight:        p.ReputationSpamComplaintWeight,
		ReputationPolicyViolationWeight:      p.ReputationPolicyViolationWeight,
		ReputationHardBounceWeight:           p.ReputationHardBounceWeight,
		ReputationUnsubscribeWeight:          p.ReputationUnsubscribeWeight,
		ReputationNegativeStreakBonusCap:     p.ReputationNegativeStreakBonusCap,
		ReputationUnsubscribeWindowSeconds:   p.ReputationUnsubscribeWindowSeconds,
		ReputationUnsubscribeThreshold:       p.ReputationUnsubscribeThreshold,
		ReputationRecoveryQuietPeriodSeconds: p.ReputationRecoveryQuietPeriodSeconds,
		ReputationRecoverySuccessesPerPoint:  p.ReputationRecoverySuccessesPerPoint,
	}
}

// patchFromOverride copies the fields a workspace's overrides set.
func patchFromOverride(row db.TenantLimitOverride) limitPatch {
	return limitPatch{
		MaxSubmissionListeners: row.MaxSubmissionListeners, MaxMtaListeners: row.MaxMtaListeners,
		MaxDomains: row.MaxDomains, MaxInboundRoutes: row.MaxInboundRoutes,
		MaxListenerCredentials:               row.MaxListenerCredentials,
		MaxListenerCredentialsPerListener:    row.MaxListenerCredentialsPerListener,
		MaxScriptSourceBytes:                 row.MaxScriptSourceBytes,
		MaxScriptRevisionsPerListener:        row.MaxScriptRevisionsPerListener,
		MaxWebhookSubscriptionsPerListener:   row.MaxWebhookSubscriptionsPerListener,
		MaxSmtpRelays:                        row.MaxSmtpRelays,
		MaxStorageIntegrations:               row.MaxStorageIntegrations,
		MaxHTTPEndpoints:                     row.MaxHTTPEndpoints,
		MaxAutoReplyTemplates:                row.MaxAutoReplyTemplates,
		MaxManualTenantSuppressions:          row.MaxManualTenantSuppressions,
		MaxRecipientSets:                     row.MaxRecipientSets,
		MaxRecipientSetMembers:               row.MaxRecipientSetMembers,
		MaxRecipientSetMembersPerSet:         row.MaxRecipientSetMembersPerSet,
		MaxDedicatedIpLeases:                 row.MaxDedicatedIpLeases,
		MaxDedicatedIpAddresses:              row.MaxDedicatedIpAddresses,
		SubmissionBaseRecipientRatePerMinute: row.SubmissionBaseRecipientRatePerMinute,
		SubmissionBurst:                      row.SubmissionBurst,
		SubmissionMaxConcurrency:             row.SubmissionMaxConcurrency,
		SubmissionMinRateMultiplier:          row.SubmissionMinRateMultiplier,
		MtaMessageRatePerMinute:              row.MtaMessageRatePerMinute,
		MtaRecipientRatePerMinute:            row.MtaRecipientRatePerMinute,
		MtaTaskRatePerMinute:                 row.MtaTaskRatePerMinute,
		MtaBurst:                             row.MtaBurst,
		MtaMaxConcurrency:                    row.MtaMaxConcurrency,
		ReputationRecoveryTargetScore:        row.ReputationRecoveryTargetScore,
		ReputationSpamComplaintWeight:        row.ReputationSpamComplaintWeight,
		ReputationPolicyViolationWeight:      row.ReputationPolicyViolationWeight,
		ReputationHardBounceWeight:           row.ReputationHardBounceWeight,
		ReputationUnsubscribeWeight:          row.ReputationUnsubscribeWeight,
		ReputationNegativeStreakBonusCap:     row.ReputationNegativeStreakBonusCap,
		ReputationUnsubscribeWindowSeconds:   row.ReputationUnsubscribeWindowSeconds,
		ReputationUnsubscribeThreshold:       row.ReputationUnsubscribeThreshold,
		ReputationRecoveryQuietPeriodSeconds: row.ReputationRecoveryQuietPeriodSeconds,
		ReputationRecoverySuccessesPerPoint:  row.ReputationRecoverySuccessesPerPoint,
	}
}

// applyPatch returns v with the patch's fields replaced. The old handler applied forty-eight fields
// in one complexity-53 function; the work is split by limit family.
func applyPatch(v limits, p limitPatch) limits {
	applyCountPatch(&v, p)
	applyRatePatch(&v, p)
	applyReputationPatch(&v, p)
	return v
}

// applyCountPatch replaces the counted limits.
func applyCountPatch(v *limits, p limitPatch) {
	setInt32(&v.MaxSubmissionListeners, p.MaxSubmissionListeners)
	setInt32(&v.MaxMtaListeners, p.MaxMtaListeners)
	setInt32(&v.MaxDomains, p.MaxDomains)
	setInt32(&v.MaxInboundRoutes, p.MaxInboundRoutes)
	setInt32(&v.MaxListenerCredentials, p.MaxListenerCredentials)
	setInt32(&v.MaxListenerCredentialsPerListener, p.MaxListenerCredentialsPerListener)
	setInt32(&v.MaxScriptSourceBytes, p.MaxScriptSourceBytes)
	setInt32(&v.MaxScriptRevisionsPerListener, p.MaxScriptRevisionsPerListener)
	setInt32(&v.MaxWebhookSubscriptionsPerListener, p.MaxWebhookSubscriptionsPerListener)
	setInt32(&v.MaxSmtpRelays, p.MaxSmtpRelays)
	setInt32(&v.MaxStorageIntegrations, p.MaxStorageIntegrations)
	setInt32(&v.MaxHTTPEndpoints, p.MaxHTTPEndpoints)
	setInt32(&v.MaxAutoReplyTemplates, p.MaxAutoReplyTemplates)
	setInt32(&v.MaxManualTenantSuppressions, p.MaxManualTenantSuppressions)
	setInt32(&v.MaxRecipientSets, p.MaxRecipientSets)
	setInt32(&v.MaxRecipientSetMembers, p.MaxRecipientSetMembers)
	setInt32(&v.MaxRecipientSetMembersPerSet, p.MaxRecipientSetMembersPerSet)
	setInt32(&v.MaxDedicatedIpLeases, p.MaxDedicatedIpLeases)
	setInt32(&v.MaxDedicatedIpAddresses, p.MaxDedicatedIpAddresses)
}

// applyRatePatch replaces the submission and MTA rate limits.
func applyRatePatch(v *limits, p limitPatch) {
	setFloat64(&v.SubmissionBaseRecipientRatePerMinute, p.SubmissionBaseRecipientRatePerMinute)
	setInt32(&v.SubmissionBurst, p.SubmissionBurst)
	setInt32(&v.SubmissionMaxConcurrency, p.SubmissionMaxConcurrency)
	setFloat64(&v.SubmissionMinRateMultiplier, p.SubmissionMinRateMultiplier)
	setFloat64(&v.MtaMessageRatePerMinute, p.MtaMessageRatePerMinute)
	setFloat64(&v.MtaRecipientRatePerMinute, p.MtaRecipientRatePerMinute)
	setFloat64(&v.MtaTaskRatePerMinute, p.MtaTaskRatePerMinute)
	setInt32(&v.MtaBurst, p.MtaBurst)
	setInt32(&v.MtaMaxConcurrency, p.MtaMaxConcurrency)
}

// applyReputationPatch replaces the reputation-policy limits.
func applyReputationPatch(v *limits, p limitPatch) {
	setInt32(&v.ReputationRecoveryTargetScore, p.ReputationRecoveryTargetScore)
	setInt32(&v.ReputationSpamComplaintWeight, p.ReputationSpamComplaintWeight)
	setInt32(&v.ReputationPolicyViolationWeight, p.ReputationPolicyViolationWeight)
	setInt32(&v.ReputationHardBounceWeight, p.ReputationHardBounceWeight)
	setInt32(&v.ReputationUnsubscribeWeight, p.ReputationUnsubscribeWeight)
	setInt32(&v.ReputationNegativeStreakBonusCap, p.ReputationNegativeStreakBonusCap)
	setInt64(&v.ReputationUnsubscribeWindowSeconds, p.ReputationUnsubscribeWindowSeconds)
	setInt64(&v.ReputationUnsubscribeThreshold, p.ReputationUnsubscribeThreshold)
	setInt64(&v.ReputationRecoveryQuietPeriodSeconds, p.ReputationRecoveryQuietPeriodSeconds)
	setInt64(&v.ReputationRecoverySuccessesPerPoint, p.ReputationRecoverySuccessesPerPoint)
}

func setInt32(dst, src *int32) {
	if src != nil {
		*dst = *src
	}
}

func setInt64(dst, src *int64) {
	if src != nil {
		*dst = *src
	}
}

func setFloat64(dst, src *float64) {
	if src != nil {
		*dst = *src
	}
}

// validatePatch checks every bound the schema enforces, so a bad limit is a 422 rather than a
// database error.
func validatePatch(p limitPatch) error {
	if err := validateCounts(p); err != nil {
		return err
	}
	if err := validateRates(p); err != nil {
		return err
	}
	return validateReputation(p)
}

// validateCounts checks the counted limits.
func validateCounts(p limitPatch) error {
	counted := []struct {
		name  string
		value *int32
	}{
		{"max_submission_listeners", p.MaxSubmissionListeners},
		{"max_mta_listeners", p.MaxMtaListeners},
		{"max_domains", p.MaxDomains},
		{"max_inbound_routes", p.MaxInboundRoutes},
		{"max_listener_credentials", p.MaxListenerCredentials},
		{"max_listener_credentials_per_listener", p.MaxListenerCredentialsPerListener},
		{"max_webhook_subscriptions_per_listener", p.MaxWebhookSubscriptionsPerListener},
		{"max_smtp_relays", p.MaxSmtpRelays},
		{"max_storage_integrations", p.MaxStorageIntegrations},
		{"max_http_endpoints", p.MaxHTTPEndpoints},
		{"max_auto_reply_templates", p.MaxAutoReplyTemplates},
		{"max_manual_tenant_suppressions", p.MaxManualTenantSuppressions},
		{"max_recipient_sets", p.MaxRecipientSets},
		{"max_recipient_set_members", p.MaxRecipientSetMembers},
		{"max_recipient_set_members_per_set", p.MaxRecipientSetMembersPerSet},
		{"max_dedicated_ip_leases", p.MaxDedicatedIpLeases},
		{"max_dedicated_ip_addresses", p.MaxDedicatedIpAddresses},
	}
	for _, field := range counted {
		if err := checkAtLeastInt32(field.name, field.value, unlimited); err != nil {
			return err
		}
	}
	if err := checkRangeInt32("max_script_source_bytes", p.MaxScriptSourceBytes, 1, maxScriptSourceBytes); err != nil {
		return err
	}
	return checkScriptRevisions(p.MaxScriptRevisionsPerListener)
}

// validateRates checks the submission and MTA rate limits.
func validateRates(p limitPatch) error {
	if err := checkPositiveFloat("submission_base_recipient_rate_per_minute", p.SubmissionBaseRecipientRatePerMinute); err != nil {
		return err
	}
	if err := checkAtLeastInt32("submission_burst", p.SubmissionBurst, 1); err != nil {
		return err
	}
	if err := checkAtLeastInt32("submission_max_concurrency", p.SubmissionMaxConcurrency, 1); err != nil {
		return err
	}
	if err := checkRangeFloat("submission_min_rate_multiplier", p.SubmissionMinRateMultiplier, 0, 1); err != nil {
		return err
	}
	if err := checkPositiveFloat("mta_message_rate_per_minute", p.MtaMessageRatePerMinute); err != nil {
		return err
	}
	if err := checkPositiveFloat("mta_recipient_rate_per_minute", p.MtaRecipientRatePerMinute); err != nil {
		return err
	}
	if err := checkPositiveFloat("mta_task_rate_per_minute", p.MtaTaskRatePerMinute); err != nil {
		return err
	}
	if err := checkAtLeastInt32("mta_burst", p.MtaBurst, 1); err != nil {
		return err
	}
	return checkAtLeastInt32("mta_max_concurrency", p.MtaMaxConcurrency, 1)
}

// validateReputation checks the reputation-policy limits.
func validateReputation(p limitPatch) error {
	if err := checkRangeInt32("reputation_recovery_target_score", p.ReputationRecoveryTargetScore, 0, 100); err != nil {
		return err
	}
	weights := []struct {
		name  string
		value *int32
	}{
		{"reputation_spam_complaint_weight", p.ReputationSpamComplaintWeight},
		{"reputation_policy_violation_weight", p.ReputationPolicyViolationWeight},
		{"reputation_hard_bounce_weight", p.ReputationHardBounceWeight},
		{"reputation_unsubscribe_weight", p.ReputationUnsubscribeWeight},
		{"reputation_negative_streak_bonus_cap", p.ReputationNegativeStreakBonusCap},
	}
	for _, field := range weights {
		if err := checkAtLeastInt32(field.name, field.value, 0); err != nil {
			return err
		}
	}
	if err := checkPositiveInt64("reputation_unsubscribe_window_seconds", p.ReputationUnsubscribeWindowSeconds); err != nil {
		return err
	}
	if err := checkAtLeastInt64("reputation_unsubscribe_threshold", p.ReputationUnsubscribeThreshold, 0); err != nil {
		return err
	}
	if err := checkAtLeastInt64("reputation_recovery_quiet_period_seconds", p.ReputationRecoveryQuietPeriodSeconds, 0); err != nil {
		return err
	}
	return checkAtLeastInt64("reputation_recovery_successes_per_point", p.ReputationRecoverySuccessesPerPoint, 1)
}

// checkScriptRevisions accepts unlimited or a retention of at least two revisions.
func checkScriptRevisions(value *int32) error {
	if value == nil || *value == unlimited || *value >= minScriptRevisions {
		return nil
	}
	return api.Invalidf("max_script_revisions_per_listener must be -1 or at least %d", minScriptRevisions)
}

func checkAtLeastInt32(name string, value *int32, low int32) error {
	if value != nil && *value < low {
		return api.Invalidf("%s must be at least %d", name, low)
	}
	return nil
}

func checkRangeInt32(name string, value *int32, low, high int32) error {
	if value != nil && (*value < low || *value > high) {
		return api.Invalidf("%s must be between %d and %d", name, low, high)
	}
	return nil
}

func checkPositiveFloat(name string, value *float64) error {
	if value != nil && *value <= 0 {
		return api.Invalidf("%s must be greater than zero", name)
	}
	return nil
}

func checkRangeFloat(name string, value *float64, low, high float64) error {
	if value != nil && (*value < low || *value > high) {
		return api.Invalidf("%s must be between %g and %g", name, low, high)
	}
	return nil
}

func checkPositiveInt64(name string, value *int64) error {
	if value != nil && *value <= 0 {
		return api.Invalidf("%s must be greater than zero", name)
	}
	return nil
}

func checkAtLeastInt64(name string, value *int64, low int64) error {
	if value != nil && *value < low {
		return api.Invalidf("%s must be at least %d", name, low)
	}
	return nil
}
