// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"errors"
	"fmt"
	"time"

	"uuid"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/jackc/pgx/v5"

	"corbie.sh/config"
	"corbie.sh/ratelimit"
	db "corbie.sh/store/postgres/gen"
)

const (
	rateLimitPolicyCacheSize = 4096
	rateLimitHashTag         = "{mta-rate-limit}"
)

var errRateLimited = ratelimit.ErrLimited

type admissionLimiter = ratelimit.Limiter
type rateLimitReservation = ratelimit.Reservation
type rateLimitBucket = ratelimit.Bucket
type pendingRateLimitReservation = ratelimit.PendingReservation
type noopRateLimitReservation = ratelimit.NoopReservation

func newAdmissionLimiterFromConfig(ctx context.Context, cfg config.SMTPMTARateLimits) (admissionLimiter, error) {
	resolved, err := config.ResolveSMTPMTARateLimits(cfg)
	if err != nil {
		return nil, err
	}
	if !resolved.Enabled {
		return nil, nil
	}

	switch resolved.Backend {
	case "memory":
		return newMemoryAdmissionLimiter(time.Duration(resolved.ReservationTTLSeconds) * time.Second), nil
	case "valkey":
		return newValkeyAdmissionLimiter(ctx, resolved)
	default:
		return nil, fmt.Errorf("smtp mta rate limits: unsupported backend %q", resolved.Backend)
	}
}

func newMemoryAdmissionLimiter(ttl time.Duration) *ratelimit.MemoryLimiter {
	return ratelimit.NewMemoryLimiter(ttl)
}

func newValkeyAdmissionLimiter(ctx context.Context, cfg config.SMTPMTARateLimits) (admissionLimiter, error) {
	return ratelimit.NewValkeyLimiter(ctx, ratelimit.ValkeyOptions{
		Addresses:         cfg.Valkey.Addresses,
		Username:          cfg.Valkey.Username,
		Password:          cfg.Valkey.Password,
		DB:                cfg.Valkey.DB,
		KeyPrefix:         cfg.Valkey.KeyPrefix,
		HashTag:           rateLimitHashTag,
		ClientName:        "corbie-smtp-mta-rate-limit",
		ConnectTimeout:    time.Duration(cfg.Valkey.ConnectTimeoutSeconds) * time.Second,
		ReservationTTL:    time.Duration(cfg.ReservationTTLSeconds) * time.Second,
		ForceSingleClient: len(cfg.Valkey.Addresses) == 1,
		TLSCAFile:         cfg.Valkey.TLSCAFile,
		TLSServerName:     cfg.Valkey.TLSServerName,
	})
}

type mtaRateLimitPolicyResolver interface {
	PoliciesForListener(context.Context, uuid.UUID) (mtaScopedRateLimitPolicies, error)
	GlobalPolicy(context.Context) (config.SMTPMTARateLimitPolicy, error)
}

type mtaScopedRateLimitPolicies struct {
	Global          config.SMTPMTARateLimitPolicy
	Tenant          config.SMTPMTARateLimitPolicy
	Listener        config.SMTPMTARateLimitPolicy
	EffectiveSource string
}

type mtaRateLimitQueryer interface {
	GetGlobalMTARateLimitOverride(context.Context) (db.GlobalMtaRateLimitOverride, error)
	GetMTARateLimitOverridesForListener(context.Context, uuid.UUID) (db.GetMTARateLimitOverridesForListenerRow, error)
}

type dbMTARateLimitPolicyResolver struct {
	queries       mtaRateLimitQueryer
	defaultPolicy config.SMTPMTARateLimitPolicy
	listeners     *expirable.LRU[uuid.UUID, mtaScopedRateLimitPolicies]
	global        *expirable.LRU[string, config.SMTPMTARateLimitPolicy]
}

func newDBMTARateLimitPolicyResolver(queries mtaRateLimitQueryer, defaultPolicy config.SMTPMTARateLimitPolicy, cacheTTL time.Duration) *dbMTARateLimitPolicyResolver {
	if cacheTTL <= 0 {
		cacheTTL = time.Duration(config.DefaultSMTPMTAPolicyCacheTTLSeconds) * time.Second
	}
	return &dbMTARateLimitPolicyResolver{
		queries:       queries,
		defaultPolicy: defaultPolicy,
		listeners:     expirable.NewLRU[uuid.UUID, mtaScopedRateLimitPolicies](rateLimitPolicyCacheSize, nil, cacheTTL),
		global:        expirable.NewLRU[string, config.SMTPMTARateLimitPolicy](1, nil, cacheTTL),
	}
}

// GlobalPolicy implements the GlobalPolicy control-plane operation for the calling tenant.
func (r *dbMTARateLimitPolicyResolver) GlobalPolicy(ctx context.Context) (config.SMTPMTARateLimitPolicy, error) {
	if r == nil {
		return config.SMTPMTARateLimitPolicy{}, nil
	}
	if cached, ok := r.global.Get("global"); ok {
		return cached, nil
	}
	policy := r.defaultPolicy
	global, err := r.queries.GetGlobalMTARateLimitOverride(ctx)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return config.SMTPMTARateLimitPolicy{}, err
		}
	} else {
		policy = policyFromGlobalOverride(global)
	}
	r.global.Add("global", policy)
	return policy, nil
}

// PoliciesForListener implements the PoliciesForListener control-plane operation for the calling tenant.
func (r *dbMTARateLimitPolicyResolver) PoliciesForListener(ctx context.Context, listenerID uuid.UUID) (mtaScopedRateLimitPolicies, error) {
	if r == nil {
		return mtaScopedRateLimitPolicies{}, nil
	}
	if cached, ok := r.listeners.Get(listenerID); ok {
		return cached, nil
	}

	row, err := r.queries.GetMTARateLimitOverridesForListener(ctx, listenerID)
	if err != nil {
		return mtaScopedRateLimitPolicies{}, err
	}
	policies := policiesFromOverrideRow(r.defaultPolicy, row)
	r.listeners.Add(listenerID, policies)
	return policies, nil
}

func policiesFromOverrideRow(defaultPolicy config.SMTPMTARateLimitPolicy, row db.GetMTARateLimitOverridesForListenerRow) mtaScopedRateLimitPolicies {
	global := defaultPolicy
	effectiveSource := "default"
	if policy, ok := policyFromPointerFields(
		row.GlobalMessageRatePerMinute,
		row.GlobalRecipientRatePerMinute,
		row.GlobalTaskRatePerMinute,
		row.GlobalBurst,
		row.GlobalMaxConcurrency,
	); ok {
		global = policy
		effectiveSource = "global"
	}
	guardrail := clampRateLimitPolicy(global, policyFromGuardrailFields(row))
	effectiveSource = rateLimitSourceIfContributes(effectiveSource, "guardrail", global, guardrail)
	tenant := guardrail
	if policy, ok := policyFromPointerFields(
		row.TenantMessageRatePerMinute,
		row.TenantRecipientRatePerMinute,
		row.TenantTaskRatePerMinute,
		row.TenantBurst,
		row.TenantMaxConcurrency,
	); ok {
		tenant = clampRateLimitPolicy(guardrail, policy)
		effectiveSource = rateLimitSourceIfContributes(effectiveSource, "tenant", guardrail, tenant)
	}
	listener := tenant
	if policy, ok := policyFromPointerFields(
		row.ListenerMessageRatePerMinute,
		row.ListenerRecipientRatePerMinute,
		row.ListenerTaskRatePerMinute,
		row.ListenerBurst,
		row.ListenerMaxConcurrency,
	); ok {
		listener = clampRateLimitPolicy(tenant, policy)
		effectiveSource = rateLimitSourceIfContributes(effectiveSource, "listener", tenant, listener)
	}
	return mtaScopedRateLimitPolicies{
		Global:          global,
		Tenant:          tenant,
		Listener:        listener,
		EffectiveSource: effectiveSource,
	}
}

func policyFromGuardrailFields(row db.GetMTARateLimitOverridesForListenerRow) config.SMTPMTARateLimitPolicy {
	return config.SMTPMTARateLimitPolicy{
		MessageRatePerMinute:   row.LimitMessageRatePerMinute,
		RecipientRatePerMinute: row.LimitRecipientRatePerMinute,
		TaskRatePerMinute:      row.LimitTaskRatePerMinute,
		Burst:                  int(row.LimitBurst),
		MaxConcurrency:         int(row.LimitMaxConcurrency),
	}
}

func policyFromGlobalOverride(override db.GlobalMtaRateLimitOverride) config.SMTPMTARateLimitPolicy {
	return config.SMTPMTARateLimitPolicy{
		MessageRatePerMinute:   override.MessageRatePerMinute,
		RecipientRatePerMinute: override.RecipientRatePerMinute,
		TaskRatePerMinute:      override.TaskRatePerMinute,
		Burst:                  int(override.Burst),
		MaxConcurrency:         int(override.MaxConcurrency),
	}
}

func policyFromPointerFields(messageRate, recipientRate, taskRate *float64, burst, maxConcurrency *int32) (config.SMTPMTARateLimitPolicy, bool) {
	if messageRate == nil || recipientRate == nil || taskRate == nil || burst == nil || maxConcurrency == nil {
		return config.SMTPMTARateLimitPolicy{}, false
	}
	return config.SMTPMTARateLimitPolicy{
		MessageRatePerMinute:   *messageRate,
		RecipientRatePerMinute: *recipientRate,
		TaskRatePerMinute:      *taskRate,
		Burst:                  int(*burst),
		MaxConcurrency:         int(*maxConcurrency),
	}, true
}

func clampRateLimitPolicy(parent, override config.SMTPMTARateLimitPolicy) config.SMTPMTARateLimitPolicy {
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

func rateLimitSourceIfContributes(inheritedSource, overrideSource string, parent, effective config.SMTPMTARateLimitPolicy) string {
	if effective.MessageRatePerMinute < parent.MessageRatePerMinute ||
		effective.RecipientRatePerMinute < parent.RecipientRatePerMinute ||
		effective.TaskRatePerMinute < parent.TaskRatePerMinute ||
		effective.Burst < parent.Burst ||
		effective.MaxConcurrency < parent.MaxConcurrency {
		return overrideSource
	}
	return inheritedSource
}
