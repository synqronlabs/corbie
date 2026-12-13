// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ratelimit

import (
	"corbie.sh/config"
	db "corbie.sh/store/postgres/gen"
)

// Policy is an MTA rate-limit policy: per-minute rates, burst, and the most tasks in flight at
// once. Every value is positive.
type Policy struct {
	MessageRatePerMinute   float64
	RecipientRatePerMinute float64
	TaskRatePerMinute      float64
	Burst                  int32
	MaxConcurrency         int32
}

// RequestPolicy is one control-plane operation's rate limit: requests per minute and burst.
type RequestPolicy struct {
	RequestsPerMinute float64
	Burst             int32
}

// The scope names the contract uses for an override and the source of an effective policy.
const (
	scopeGlobal   = "global"
	scopeTenant   = "tenant"
	scopeListener = "listener"

	sourceDefault   = "default"
	sourceGlobal    = "global"
	sourceGuardrail = "guardrail"
	sourceTenant    = "tenant"
	sourceListener  = "listener"
)

// defaultPolicy is the base every MTA scope inherits when no override exists: the MTA's
// compiled-in default policy.
func defaultPolicy() Policy {
	return Policy{
		MessageRatePerMinute:   config.DefaultSMTPMTARateLimitMessageRatePerMinute,
		RecipientRatePerMinute: config.DefaultSMTPMTARateLimitRecipientRatePerMinute,
		TaskRatePerMinute:      config.DefaultSMTPMTARateLimitTaskRatePerMinute,
		Burst:                  int32(config.DefaultSMTPMTARateLimitBurst),
		MaxConcurrency:         int32(config.DefaultSMTPMTARateLimitMaxConcurrency),
	}
}

// policyFromGlobal reads the global override row.
func policyFromGlobal(row db.GlobalMtaRateLimitOverride) Policy {
	return Policy{
		MessageRatePerMinute:   row.MessageRatePerMinute,
		RecipientRatePerMinute: row.RecipientRatePerMinute,
		TaskRatePerMinute:      row.TaskRatePerMinute,
		Burst:                  row.Burst,
		MaxConcurrency:         row.MaxConcurrency,
	}
}

// policyFromTenant reads a tenant override row.
func policyFromTenant(row db.TenantMtaRateLimitOverride) Policy {
	return Policy{
		MessageRatePerMinute:   row.MessageRatePerMinute,
		RecipientRatePerMinute: row.RecipientRatePerMinute,
		TaskRatePerMinute:      row.TaskRatePerMinute,
		Burst:                  row.Burst,
		MaxConcurrency:         row.MaxConcurrency,
	}
}

// policyFromListener reads a listener override row.
func policyFromListener(row db.ListenerMtaRateLimitOverride) Policy {
	return Policy{
		MessageRatePerMinute:   row.MessageRatePerMinute,
		RecipientRatePerMinute: row.RecipientRatePerMinute,
		TaskRatePerMinute:      row.TaskRatePerMinute,
		Burst:                  row.Burst,
		MaxConcurrency:         row.MaxConcurrency,
	}
}

// policyFromLimits reads the tenant's guardrail from a listener's combined override row.
func policyFromLimits(row db.GetMTARateLimitOverridesForListenerRow) Policy {
	return Policy{
		MessageRatePerMinute:   row.LimitMessageRatePerMinute,
		RecipientRatePerMinute: row.LimitRecipientRatePerMinute,
		TaskRatePerMinute:      row.LimitTaskRatePerMinute,
		Burst:                  row.LimitBurst,
		MaxConcurrency:         row.LimitMaxConcurrency,
	}
}

// policyFromQuotas reads the tenant's guardrail from its effective quotas.
func policyFromQuotas(row db.GetEffectiveTenantQuotasRow) Policy {
	return Policy{
		MessageRatePerMinute:   row.MtaMessageRatePerMinute,
		RecipientRatePerMinute: row.MtaRecipientRatePerMinute,
		TaskRatePerMinute:      row.MtaTaskRatePerMinute,
		Burst:                  row.MtaBurst,
		MaxConcurrency:         row.MtaMaxConcurrency,
	}
}

// policyFromPointers reads a fully present override from a combined row; a row with any column
// missing has no override.
func policyFromPointers(messageRate, recipientRate, taskRate *float64, burst, maxConcurrency *int32) (Policy, bool) {
	if messageRate == nil || recipientRate == nil || taskRate == nil || burst == nil || maxConcurrency == nil {
		return Policy{}, false
	}
	return Policy{
		MessageRatePerMinute:   *messageRate,
		RecipientRatePerMinute: *recipientRate,
		TaskRatePerMinute:      *taskRate,
		Burst:                  *burst,
		MaxConcurrency:         *maxConcurrency,
	}, true
}

// effectivePolicy is the override where it exists and the inherited policy otherwise.
func effectivePolicy(base, override Policy, found bool) Policy {
	if found {
		return override
	}
	return base
}

// effectiveSource is the override's source where it exists and the inherited source otherwise.
func effectiveSource(baseSource, overrideSource string, found bool) string {
	if found {
		return overrideSource
	}
	return baseSource
}

// inheritedOrStricter clamps an override to what it inherits. An override may only narrow a policy.
func inheritedOrStricter(parent, override Policy, found bool) Policy {
	if !found {
		return parent
	}
	return clamp(parent, override)
}

// clamp lowers every value of override that exceeds parent.
func clamp(parent, override Policy) Policy {
	policy := override
	if policy.MessageRatePerMinute > parent.MessageRatePerMinute {
		policy.MessageRatePerMinute = parent.MessageRatePerMinute
	}
	if policy.RecipientRatePerMinute > parent.RecipientRatePerMinute {
		policy.RecipientRatePerMinute = parent.RecipientRatePerMinute
	}
	if policy.TaskRatePerMinute > parent.TaskRatePerMinute {
		policy.TaskRatePerMinute = parent.TaskRatePerMinute
	}
	if policy.Burst > parent.Burst {
		policy.Burst = parent.Burst
	}
	if policy.MaxConcurrency > parent.MaxConcurrency {
		policy.MaxConcurrency = parent.MaxConcurrency
	}
	return policy
}

// sourceIfContributes reports the override's source when it tightens at least one value, and the
// inherited source when it changes nothing.
func sourceIfContributes(inheritedSource, overrideSource string, parent, effective Policy) string {
	if effective.MessageRatePerMinute < parent.MessageRatePerMinute ||
		effective.RecipientRatePerMinute < parent.RecipientRatePerMinute ||
		effective.TaskRatePerMinute < parent.TaskRatePerMinute ||
		effective.Burst < parent.Burst ||
		effective.MaxConcurrency < parent.MaxConcurrency {
		return overrideSource
	}
	return inheritedSource
}

// listenerPolicy reads the listener's own override from a combined row.
func listenerPolicy(row db.GetMTARateLimitOverridesForListenerRow) (Policy, bool) {
	return policyFromPointers(
		row.ListenerMessageRatePerMinute, row.ListenerRecipientRatePerMinute, row.ListenerTaskRatePerMinute,
		row.ListenerBurst, row.ListenerMaxConcurrency,
	)
}

// listenerParent is what a listener override inherits: the tenant's policy after the guardrail,
// and the source that contributes the tightening.
func listenerParent(row db.GetMTARateLimitOverridesForListenerRow) (Policy, string) {
	base := defaultPolicy()
	source := sourceDefault
	if global, ok := policyFromPointers(
		row.GlobalMessageRatePerMinute, row.GlobalRecipientRatePerMinute, row.GlobalTaskRatePerMinute,
		row.GlobalBurst, row.GlobalMaxConcurrency,
	); ok {
		base, source = global, sourceGlobal
	}
	guardrail := clamp(base, policyFromLimits(row))
	source = sourceIfContributes(source, sourceGuardrail, base, guardrail)
	parent := guardrail
	if tenantPolicy, ok := policyFromPointers(
		row.TenantMessageRatePerMinute, row.TenantRecipientRatePerMinute, row.TenantTaskRatePerMinute,
		row.TenantBurst, row.TenantMaxConcurrency,
	); ok {
		parent = clamp(guardrail, tenantPolicy)
		source = sourceIfContributes(source, sourceTenant, guardrail, parent)
	}
	return parent, source
}

// policyOrNil returns the stored policy, or nil when the scope has no override.
func policyOrNil(policy Policy, found bool) *Policy {
	if !found {
		return nil
	}
	return &policy
}
