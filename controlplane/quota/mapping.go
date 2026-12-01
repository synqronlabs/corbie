package quota

import (
	stduuid "uuid"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	db "corbie.sh/store/postgres/gen"
)

// toProfileAPI maps a stored profile with its limits.
func toProfileAPI(row db.GetLimitProfileWithLimitsByRefRow) gen.TenantGuardrailProfile {
	return gen.TenantGuardrailProfile{
		ID: stduuid.UUID(row.ProfileID), ProfileRef: row.ProfileRef, DisplayName: row.DisplayName,
		Description: optionalNilString(row.Description), IsActive: row.IsActive, IsDefault: row.IsDefault,
		Limits: quotaValuesAPI(limitsFromProfileRow(row)),
	}
}

// toListedProfileAPI maps a profile from a list query.
func toListedProfileAPI(row db.ListLimitProfilesRow) gen.TenantGuardrailProfile {
	return gen.TenantGuardrailProfile{
		ID: stduuid.UUID(row.ProfileID), ProfileRef: row.ProfileRef, DisplayName: row.DisplayName,
		Description: optionalNilString(row.Description), IsActive: row.IsActive, IsDefault: row.IsDefault,
		Limits: quotaValuesAPI(limitsFromListRow(row)),
	}
}

// toQuotaAPI maps a workspace's quotas and usage.
func toQuotaAPI(view View) gen.TenantQuota {
	return gen.TenantQuota{
		TenantID:   stduuid.UUID(view.TenantID),
		TenantSlug: view.TenantSlug,
		GuardrailProfile: gen.TenantQuotaGuardrailProfile{
			ID: stduuid.UUID(view.Effective.ProfileID), ProfileRef: view.Effective.ProfileRef,
			DisplayName: view.Effective.ProfileDisplayName, IsActive: view.Effective.ProfileIsActive,
		},
		Effective: toEffectiveAPI(view.Effective),
		Usage:     toUsageAPI(view.Usage),
		OverLimit: gen.TenantQuotaOverLimit(view.OverLimit),
	}
}

// toOverridesAPI maps a workspace's overrides.
func toOverridesAPI(overrides Overrides) gen.TenantGuardrailOverrides {
	return gen.TenantGuardrailOverrides{
		TenantID:   stduuid.UUID(overrides.TenantID),
		TenantSlug: overrides.TenantSlug,
		Overrides:  quotaValuesFromPatchAPI(overrides.Limits),
	}
}

// toEffectiveAPI maps the effective limits. The contract's identity-provider, Rspamd, and abuse
// fields have no stored value and stay unset.
func toEffectiveAPI(row db.GetEffectiveTenantQuotasRow) gen.EffectiveTenantQuotas {
	return gen.EffectiveTenantQuotas{
		ProfileID: stduuid.UUID(row.ProfileID), ProfileRef: row.ProfileRef,
		ProfileDisplayName: row.ProfileDisplayName, ProfileIsActive: row.ProfileIsActive,
		MaxSubmissionListeners:               optLimit(row.MaxSubmissionListeners),
		MaxMtaListeners:                      optLimit(row.MaxMtaListeners),
		MaxDomains:                           optLimit(row.MaxDomains),
		MaxInboundRoutes:                     optLimit(row.MaxInboundRoutes),
		MaxListenerCredentials:               optLimit(row.MaxListenerCredentials),
		MaxListenerCredentialsPerListener:    optLimit(row.MaxListenerCredentialsPerListener),
		MaxScriptSourceBytes:                 optLimit(row.MaxScriptSourceBytes),
		MaxScriptRevisionsPerListener:        optLimit(row.MaxScriptRevisionsPerListener),
		MaxSMTPRelays:                        optLimit(row.MaxSmtpRelays),
		MaxStorageIntegrations:               optLimit(row.MaxStorageIntegrations),
		MaxHTTPEndpoints:                     optLimit(row.MaxHTTPEndpoints),
		MaxAutoReplyTemplates:                optLimit(row.MaxAutoReplyTemplates),
		MaxManualTenantSuppressions:          optLimit(row.MaxManualTenantSuppressions),
		MaxRecipientSets:                     optLimit(row.MaxRecipientSets),
		MaxRecipientSetMembers:               optLimit(row.MaxRecipientSetMembers),
		MaxRecipientSetMembersPerSet:         optLimit(row.MaxRecipientSetMembersPerSet),
		MaxDedicatedIPLeases:                 optLimit(row.MaxDedicatedIpLeases),
		MaxDedicatedIPAddresses:              optLimit(row.MaxDedicatedIpAddresses),
		SubmissionBaseRecipientRatePerMinute: optPositiveNumber(row.SubmissionBaseRecipientRatePerMinute),
		SubmissionBurst:                      optPositiveInt32(row.SubmissionBurst),
		SubmissionMaxConcurrency:             optPositiveInt32(row.SubmissionMaxConcurrency),
		SubmissionMinRateMultiplier:          optUnitInterval(row.SubmissionMinRateMultiplier),
		MtaMessageRatePerMinute:              optPositiveNumber(row.MtaMessageRatePerMinute),
		MtaRecipientRatePerMinute:            optPositiveNumber(row.MtaRecipientRatePerMinute),
		MtaTaskRatePerMinute:                 optPositiveNumber(row.MtaTaskRatePerMinute),
		MtaBurst:                             optPositiveInt32(row.MtaBurst),
		MtaMaxConcurrency:                    optPositiveInt32(row.MtaMaxConcurrency),
		ReputationRecoveryTargetScore:        optScore(row.ReputationRecoveryTargetScore),
		ReputationSpamComplaintWeight:        optInt32(row.ReputationSpamComplaintWeight),
		ReputationPolicyViolationWeight:      optInt32(row.ReputationPolicyViolationWeight),
		ReputationHardBounceWeight:           optInt32(row.ReputationHardBounceWeight),
		ReputationUnsubscribeWeight:          optInt32(row.ReputationUnsubscribeWeight),
		ReputationNegativeStreakBonusCap:     optInt32(row.ReputationNegativeStreakBonusCap),
		ReputationUnsubscribeWindowSeconds:   optPositiveInt64(row.ReputationUnsubscribeWindowSeconds),
		ReputationUnsubscribeThreshold:       optNonNegativeInt64(row.ReputationUnsubscribeThreshold),
		ReputationRecoveryQuietPeriodSeconds: optNonNegativeInt64(row.ReputationRecoveryQuietPeriodSeconds),
		ReputationRecoverySuccessesPerPoint:  optPositiveInt64(row.ReputationRecoverySuccessesPerPoint),
	}
}

// toUsageAPI maps current usage, including the listener- and set-scoped high-watermarks.
func toUsageAPI(row db.GetTenantQuotaUsageRow) gen.TenantQuotaUsage {
	usage := gen.TenantQuotaUsage{
		SubmissionListeners:      gen.NonNegativeInt64(row.SubmissionListeners),
		MtaListeners:             gen.NonNegativeInt64(row.MtaListeners),
		Domains:                  gen.NonNegativeInt64(row.Domains),
		InboundRoutes:            gen.NonNegativeInt64(row.InboundRoutes),
		ListenerCredentials:      gen.NonNegativeInt64(row.ListenerCredentials),
		ScriptSourceBytes:        gen.NonNegativeInt64(row.ScriptSourceBytes),
		SMTPRelays:               gen.NonNegativeInt64(row.SmtpRelays),
		StorageIntegrations:      gen.NonNegativeInt64(row.StorageIntegrations),
		HTTPEndpoints:            gen.NonNegativeInt64(row.HTTPEndpoints),
		AutoReplyTemplates:       gen.NonNegativeInt64(row.AutoReplyTemplates),
		IdentityProviders:        0,
		ManualTenantSuppressions: gen.NonNegativeInt64(row.ManualTenantSuppressions),
		RecipientSets:            gen.NonNegativeInt64(row.RecipientSets),
		RecipientSetMembers:      gen.NonNegativeInt64(row.RecipientSetMembers),
		DedicatedIPLeases:        gen.NonNegativeInt64(row.DedicatedIpLeases),
		DedicatedIPAddresses:     gen.NonNegativeInt64(row.DedicatedIpAddresses),
	}
	if scoped, ok := decodeListenerScopedUsage(row.ListenerCredentialsPerListener); ok {
		usage.ListenerCredentialsPerListener = gen.NewOptListenerScopedQuotaUsage(listenerScopedAPI(scoped))
	}
	if scoped, ok := decodeListenerScopedUsage(row.ScriptRevisionsPerListener); ok {
		usage.ScriptRevisionsPerListener = gen.NewOptListenerScopedQuotaUsage(listenerScopedAPI(scoped))
	}
	if scoped, ok := decodeSetScopedUsage(row.RecipientSetMembersPerSet); ok {
		usage.RecipientSetMembersPerSet = gen.NewOptRecipientSetScopedQuotaUsage(gen.RecipientSetScopedQuotaUsage{
			Usage:          gen.NonNegativeInt64(scoped.Usage),
			RecipientSetID: stduuid.UUID(scoped.RecipientSetID),
			SetRef:         scoped.SetRef,
			DisplayName:    optionalNilString(scoped.DisplayName),
		})
	}
	return usage
}

// listenerScopedAPI maps one listener high-watermark.
func listenerScopedAPI(scoped listenerScopedQuotaUsage) gen.ListenerScopedQuotaUsage {
	return gen.ListenerScopedQuotaUsage{
		Usage:               gen.NonNegativeInt64(scoped.Usage),
		ListenerID:          stduuid.UUID(scoped.ListenerID),
		ListenerDisplayName: scoped.ListenerDisplayName,
	}
}

// quotaValuesAPI maps a complete set of limits.
func quotaValuesAPI(v limits) gen.QuotaValues {
	return gen.QuotaValues{
		MaxSubmissionListeners:               optLimit(v.MaxSubmissionListeners),
		MaxMtaListeners:                      optLimit(v.MaxMtaListeners),
		MaxDomains:                           optLimit(v.MaxDomains),
		MaxInboundRoutes:                     optLimit(v.MaxInboundRoutes),
		MaxListenerCredentials:               optLimit(v.MaxListenerCredentials),
		MaxListenerCredentialsPerListener:    optLimit(v.MaxListenerCredentialsPerListener),
		MaxScriptSourceBytes:                 optLimit(v.MaxScriptSourceBytes),
		MaxScriptRevisionsPerListener:        optLimit(v.MaxScriptRevisionsPerListener),
		MaxSMTPRelays:                        optLimit(v.MaxSmtpRelays),
		MaxStorageIntegrations:               optLimit(v.MaxStorageIntegrations),
		MaxHTTPEndpoints:                     optLimit(v.MaxHTTPEndpoints),
		MaxAutoReplyTemplates:                optLimit(v.MaxAutoReplyTemplates),
		MaxManualTenantSuppressions:          optLimit(v.MaxManualTenantSuppressions),
		MaxRecipientSets:                     optLimit(v.MaxRecipientSets),
		MaxRecipientSetMembers:               optLimit(v.MaxRecipientSetMembers),
		MaxRecipientSetMembersPerSet:         optLimit(v.MaxRecipientSetMembersPerSet),
		MaxDedicatedIPLeases:                 optLimit(v.MaxDedicatedIpLeases),
		MaxDedicatedIPAddresses:              optLimit(v.MaxDedicatedIpAddresses),
		SubmissionBaseRecipientRatePerMinute: optPositiveNumber(v.SubmissionBaseRecipientRatePerMinute),
		SubmissionBurst:                      optPositiveInt32(v.SubmissionBurst),
		SubmissionMaxConcurrency:             optPositiveInt32(v.SubmissionMaxConcurrency),
		SubmissionMinRateMultiplier:          optUnitInterval(v.SubmissionMinRateMultiplier),
		MtaMessageRatePerMinute:              optPositiveNumber(v.MtaMessageRatePerMinute),
		MtaRecipientRatePerMinute:            optPositiveNumber(v.MtaRecipientRatePerMinute),
		MtaTaskRatePerMinute:                 optPositiveNumber(v.MtaTaskRatePerMinute),
		MtaBurst:                             optPositiveInt32(v.MtaBurst),
		MtaMaxConcurrency:                    optPositiveInt32(v.MtaMaxConcurrency),
		ReputationRecoveryTargetScore:        optScore(v.ReputationRecoveryTargetScore),
		ReputationSpamComplaintWeight:        optInt32(v.ReputationSpamComplaintWeight),
		ReputationPolicyViolationWeight:      optInt32(v.ReputationPolicyViolationWeight),
		ReputationHardBounceWeight:           optInt32(v.ReputationHardBounceWeight),
		ReputationUnsubscribeWeight:          optInt32(v.ReputationUnsubscribeWeight),
		ReputationNegativeStreakBonusCap:     optInt32(v.ReputationNegativeStreakBonusCap),
		ReputationUnsubscribeWindowSeconds:   optPositiveInt64(v.ReputationUnsubscribeWindowSeconds),
		ReputationUnsubscribeThreshold:       optNonNegativeInt64(v.ReputationUnsubscribeThreshold),
		ReputationRecoveryQuietPeriodSeconds: optNonNegativeInt64(v.ReputationRecoveryQuietPeriodSeconds),
		ReputationRecoverySuccessesPerPoint:  optPositiveInt64(v.ReputationRecoverySuccessesPerPoint),
	}
}

// quotaValuesFromPatchAPI maps a partial set of limits, leaving absent fields unset.
func quotaValuesFromPatchAPI(p limitPatch) gen.QuotaValues {
	return gen.QuotaValues{
		MaxSubmissionListeners:               optLimitFromInt32(p.MaxSubmissionListeners),
		MaxMtaListeners:                      optLimitFromInt32(p.MaxMtaListeners),
		MaxDomains:                           optLimitFromInt32(p.MaxDomains),
		MaxInboundRoutes:                     optLimitFromInt32(p.MaxInboundRoutes),
		MaxListenerCredentials:               optLimitFromInt32(p.MaxListenerCredentials),
		MaxListenerCredentialsPerListener:    optLimitFromInt32(p.MaxListenerCredentialsPerListener),
		MaxScriptSourceBytes:                 optLimitFromInt32(p.MaxScriptSourceBytes),
		MaxScriptRevisionsPerListener:        optLimitFromInt32(p.MaxScriptRevisionsPerListener),
		MaxSMTPRelays:                        optLimitFromInt32(p.MaxSmtpRelays),
		MaxStorageIntegrations:               optLimitFromInt32(p.MaxStorageIntegrations),
		MaxHTTPEndpoints:                     optLimitFromInt32(p.MaxHTTPEndpoints),
		MaxAutoReplyTemplates:                optLimitFromInt32(p.MaxAutoReplyTemplates),
		MaxManualTenantSuppressions:          optLimitFromInt32(p.MaxManualTenantSuppressions),
		MaxRecipientSets:                     optLimitFromInt32(p.MaxRecipientSets),
		MaxRecipientSetMembers:               optLimitFromInt32(p.MaxRecipientSetMembers),
		MaxRecipientSetMembersPerSet:         optLimitFromInt32(p.MaxRecipientSetMembersPerSet),
		MaxDedicatedIPLeases:                 optLimitFromInt32(p.MaxDedicatedIpLeases),
		MaxDedicatedIPAddresses:              optLimitFromInt32(p.MaxDedicatedIpAddresses),
		SubmissionBaseRecipientRatePerMinute: optPositiveNumberFromFloat(p.SubmissionBaseRecipientRatePerMinute),
		SubmissionBurst:                      optPositiveInt32FromInt32(p.SubmissionBurst),
		SubmissionMaxConcurrency:             optPositiveInt32FromInt32(p.SubmissionMaxConcurrency),
		SubmissionMinRateMultiplier:          optUnitIntervalFromFloat(p.SubmissionMinRateMultiplier),
		MtaMessageRatePerMinute:              optPositiveNumberFromFloat(p.MtaMessageRatePerMinute),
		MtaRecipientRatePerMinute:            optPositiveNumberFromFloat(p.MtaRecipientRatePerMinute),
		MtaTaskRatePerMinute:                 optPositiveNumberFromFloat(p.MtaTaskRatePerMinute),
		MtaBurst:                             optPositiveInt32FromInt32(p.MtaBurst),
		MtaMaxConcurrency:                    optPositiveInt32FromInt32(p.MtaMaxConcurrency),
		ReputationRecoveryTargetScore:        optScoreFromInt32(p.ReputationRecoveryTargetScore),
		ReputationSpamComplaintWeight:        optInt32FromInt32(p.ReputationSpamComplaintWeight),
		ReputationPolicyViolationWeight:      optInt32FromInt32(p.ReputationPolicyViolationWeight),
		ReputationHardBounceWeight:           optInt32FromInt32(p.ReputationHardBounceWeight),
		ReputationUnsubscribeWeight:          optInt32FromInt32(p.ReputationUnsubscribeWeight),
		ReputationNegativeStreakBonusCap:     optInt32FromInt32(p.ReputationNegativeStreakBonusCap),
		ReputationUnsubscribeWindowSeconds:   optPositiveInt64FromInt64(p.ReputationUnsubscribeWindowSeconds),
		ReputationUnsubscribeThreshold:       optNonNegativeInt64FromInt64(p.ReputationUnsubscribeThreshold),
		ReputationRecoveryQuietPeriodSeconds: optNonNegativeInt64FromInt64(p.ReputationRecoveryQuietPeriodSeconds),
		ReputationRecoverySuccessesPerPoint:  optPositiveInt64FromInt64(p.ReputationRecoverySuccessesPerPoint),
	}
}

// limitsFromAPI maps a request's limit values to a patch. The contract still carries fields for
// removed features; naming one is a validation error rather than silent data loss.
func limitsFromAPI(values gen.QuotaValues) (limitPatch, error) {
	if err := rejectUnsupportedLimits(values); err != nil {
		return limitPatch{}, err
	}
	return limitPatch{
		MaxSubmissionListeners:               int32FromLimit(values.MaxSubmissionListeners),
		MaxMtaListeners:                      int32FromLimit(values.MaxMtaListeners),
		MaxDomains:                           int32FromLimit(values.MaxDomains),
		MaxInboundRoutes:                     int32FromLimit(values.MaxInboundRoutes),
		MaxListenerCredentials:               int32FromLimit(values.MaxListenerCredentials),
		MaxListenerCredentialsPerListener:    int32FromLimit(values.MaxListenerCredentialsPerListener),
		MaxScriptSourceBytes:                 int32FromLimit(values.MaxScriptSourceBytes),
		MaxScriptRevisionsPerListener:        int32FromLimit(values.MaxScriptRevisionsPerListener),
		MaxSmtpRelays:                        int32FromLimit(values.MaxSMTPRelays),
		MaxStorageIntegrations:               int32FromLimit(values.MaxStorageIntegrations),
		MaxHTTPEndpoints:                     int32FromLimit(values.MaxHTTPEndpoints),
		MaxAutoReplyTemplates:                int32FromLimit(values.MaxAutoReplyTemplates),
		MaxManualTenantSuppressions:          int32FromLimit(values.MaxManualTenantSuppressions),
		MaxRecipientSets:                     int32FromLimit(values.MaxRecipientSets),
		MaxRecipientSetMembers:               int32FromLimit(values.MaxRecipientSetMembers),
		MaxRecipientSetMembersPerSet:         int32FromLimit(values.MaxRecipientSetMembersPerSet),
		MaxDedicatedIpLeases:                 int32FromLimit(values.MaxDedicatedIPLeases),
		MaxDedicatedIpAddresses:              int32FromLimit(values.MaxDedicatedIPAddresses),
		SubmissionBaseRecipientRatePerMinute: floatFromPositiveNumber(values.SubmissionBaseRecipientRatePerMinute),
		SubmissionBurst:                      int32FromPositiveInt32(values.SubmissionBurst),
		SubmissionMaxConcurrency:             int32FromPositiveInt32(values.SubmissionMaxConcurrency),
		SubmissionMinRateMultiplier:          floatFromUnitInterval(values.SubmissionMinRateMultiplier),
		MtaMessageRatePerMinute:              floatFromPositiveNumber(values.MtaMessageRatePerMinute),
		MtaRecipientRatePerMinute:            floatFromPositiveNumber(values.MtaRecipientRatePerMinute),
		MtaTaskRatePerMinute:                 floatFromPositiveNumber(values.MtaTaskRatePerMinute),
		MtaBurst:                             int32FromPositiveInt32(values.MtaBurst),
		MtaMaxConcurrency:                    int32FromPositiveInt32(values.MtaMaxConcurrency),
		ReputationRecoveryTargetScore:        int32FromScore(values.ReputationRecoveryTargetScore),
		ReputationSpamComplaintWeight:        int32FromOpt(values.ReputationSpamComplaintWeight),
		ReputationPolicyViolationWeight:      int32FromOpt(values.ReputationPolicyViolationWeight),
		ReputationHardBounceWeight:           int32FromOpt(values.ReputationHardBounceWeight),
		ReputationUnsubscribeWeight:          int32FromOpt(values.ReputationUnsubscribeWeight),
		ReputationNegativeStreakBonusCap:     int32FromOpt(values.ReputationNegativeStreakBonusCap),
		ReputationUnsubscribeWindowSeconds:   int64FromPositiveInt64(values.ReputationUnsubscribeWindowSeconds),
		ReputationUnsubscribeThreshold:       int64FromNonNegativeInt64(values.ReputationUnsubscribeThreshold),
		ReputationRecoveryQuietPeriodSeconds: int64FromNonNegativeInt64(values.ReputationRecoveryQuietPeriodSeconds),
		ReputationRecoverySuccessesPerPoint:  int64FromPositiveInt64(values.ReputationRecoverySuccessesPerPoint),
	}, nil
}

// rejectUnsupportedLimits names the contract fields the core schema no longer stores.
func rejectUnsupportedLimits(values gen.QuotaValues) error {
	unsupported := []struct {
		name string
		set  bool
	}{
		{"max_identity_providers", values.MaxIdentityProviders.IsSet()},
		{"mta_rspamd_scanning_enabled", values.MtaRspamdScanningEnabled.IsSet()},
		{"abuse_control_enabled", values.AbuseControlEnabled.IsSet()},
		{"abuse_auto_pause_enabled", values.AbuseAutoPauseEnabled.IsSet()},
		{"abuse_evaluation_window_seconds", values.AbuseEvaluationWindowSeconds.IsSet()},
		{"abuse_min_egress_tasks", values.AbuseMinEgressTasks.IsSet()},
		{"abuse_suppressed_send_rate_threshold", values.AbuseSuppressedSendRateThreshold.IsSet()},
		{"abuse_suppression_applied_rate_threshold", values.AbuseSuppressionAppliedRateThreshold.IsSet()},
		{"abuse_spam_complaint_rate_threshold", values.AbuseSpamComplaintRateThreshold.IsSet()},
		{"abuse_hard_bounce_rate_threshold", values.AbuseHardBounceRateThreshold.IsSet()},
		{"abuse_policy_violation_rate_threshold", values.AbusePolicyViolationRateThreshold.IsSet()},
		{"abuse_unsubscribe_rate_threshold", values.AbuseUnsubscribeRateThreshold.IsSet()},
		{"abuse_low_reputation_score_threshold", values.AbuseLowReputationScoreThreshold.IsSet()},
	}
	for _, field := range unsupported {
		if field.set {
			return api.Invalidf("%s is not a stored limit", field.name)
		}
	}
	return nil
}

func optionalNilString(value *string) gen.OptNilString {
	if value == nil {
		return gen.OptNilString{}
	}
	return gen.NewOptNilString(*value)
}

func optLimit(value int32) gen.OptQuotaLimitInt32 {
	return gen.NewOptQuotaLimitInt32(gen.QuotaLimitInt32(value))
}

func optLimitFromInt32(value *int32) gen.OptQuotaLimitInt32 {
	if value == nil {
		return gen.OptQuotaLimitInt32{}
	}
	return optLimit(*value)
}

func optPositiveNumber(value float64) gen.OptPositiveNumber {
	return gen.NewOptPositiveNumber(gen.PositiveNumber(value))
}

func optPositiveNumberFromFloat(value *float64) gen.OptPositiveNumber {
	if value == nil {
		return gen.OptPositiveNumber{}
	}
	return optPositiveNumber(*value)
}

func optPositiveInt32(value int32) gen.OptPositiveInt32 {
	return gen.NewOptPositiveInt32(gen.PositiveInt32(value))
}

func optPositiveInt32FromInt32(value *int32) gen.OptPositiveInt32 {
	if value == nil {
		return gen.OptPositiveInt32{}
	}
	return optPositiveInt32(*value)
}

func optUnitInterval(value float64) gen.OptUnitInterval {
	return gen.NewOptUnitInterval(gen.UnitInterval(value))
}

func optUnitIntervalFromFloat(value *float64) gen.OptUnitInterval {
	if value == nil {
		return gen.OptUnitInterval{}
	}
	return optUnitInterval(*value)
}

func optScore(value int32) gen.OptScoreInt32 {
	return gen.NewOptScoreInt32(gen.ScoreInt32(value))
}

func optScoreFromInt32(value *int32) gen.OptScoreInt32 {
	if value == nil {
		return gen.OptScoreInt32{}
	}
	return optScore(*value)
}

func optInt32(value int32) gen.OptInt32 {
	return gen.NewOptInt32(value)
}

func optInt32FromInt32(value *int32) gen.OptInt32 {
	if value == nil {
		return gen.OptInt32{}
	}
	return optInt32(*value)
}

func optPositiveInt64(value int64) gen.OptPositiveInt64 {
	return gen.NewOptPositiveInt64(gen.PositiveInt64(value))
}

func optPositiveInt64FromInt64(value *int64) gen.OptPositiveInt64 {
	if value == nil {
		return gen.OptPositiveInt64{}
	}
	return optPositiveInt64(*value)
}

func optNonNegativeInt64(value int64) gen.OptNonNegativeInt64 {
	return gen.NewOptNonNegativeInt64(gen.NonNegativeInt64(value))
}

func optNonNegativeInt64FromInt64(value *int64) gen.OptNonNegativeInt64 {
	if value == nil {
		return gen.OptNonNegativeInt64{}
	}
	return optNonNegativeInt64(*value)
}

func int32FromLimit(value gen.OptQuotaLimitInt32) *int32 {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	out := int32(v)
	return &out
}

func floatFromPositiveNumber(value gen.OptPositiveNumber) *float64 {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	out := float64(v)
	return &out
}

func int32FromPositiveInt32(value gen.OptPositiveInt32) *int32 {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	out := int32(v)
	return &out
}

func floatFromUnitInterval(value gen.OptUnitInterval) *float64 {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	out := float64(v)
	return &out
}

func int32FromScore(value gen.OptScoreInt32) *int32 {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	out := int32(v)
	return &out
}

func int32FromOpt(value gen.OptInt32) *int32 {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	return &v
}

func int64FromPositiveInt64(value gen.OptPositiveInt64) *int64 {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	out := int64(v)
	return &out
}

func int64FromNonNegativeInt64(value gen.OptNonNegativeInt64) *int64 {
	v, ok := value.Get()
	if !ok {
		return nil
	}
	out := int64(v)
	return &out
}
