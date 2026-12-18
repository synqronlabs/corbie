// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"uuid"

	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/config"
	"corbie.sh/ratelimit"
	"corbie.sh/telemetry"
)

type rateLimitScope struct {
	TenantID   uuid.UUID
	ListenerID uuid.UUID
}

// reasonRateLimiterUnavailable is the command reason for a limiter error that is not a refusal: the
// limiter's backend, or the policy lookup a reservation needs, failed. It stays apart from the
// refusal reasons so an outage is not counted, or answered, as a client over its quota.
const reasonRateLimiterUnavailable = "rate_limiter_unavailable"

// rateLimitRefused reports whether err is a quota refusal rather than a limiter failure.
func rateLimitRefused(err error) bool {
	return errors.Is(err, errRateLimited)
}

// rateLimitReason is the command reason for a limiter error: refusedReason for a refusal,
// otherwise reasonRateLimiterUnavailable.
func rateLimitReason(err error, refusedReason string) string {
	if rateLimitRefused(err) {
		return refusedReason
	}
	return reasonRateLimiterUnavailable
}

// smtpRateLimitSessionError answers a new session the limiter did not admit. A refusal says the
// service is rate limited; a limiter failure gets a generic temporary failure.
func smtpRateLimitSessionError(err error) *ravenserver.SMTPError {
	if rateLimitRefused(err) {
		return &ravenserver.SMTPError{
			Code:         421,
			EnhancedCode: ravenserver.EnhancedCode{4, 7, 0},
			Message:      "service temporarily rate limited",
		}
	}
	return &ravenserver.SMTPError{
		Code:         421,
		EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
		Message:      "service temporarily unavailable",
	}
}

// smtpRateLimitCommandError answers a command the limiter did not admit, as
// smtpRateLimitSessionError answers a session.
func smtpRateLimitCommandError(err error) *ravenserver.SMTPError {
	if rateLimitRefused(err) {
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 7, 0},
			Message:      "temporarily rate limited",
		}
	}
	return &ravenserver.SMTPError{
		Code:         451,
		EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
		Message:      "temporary local failure",
	}
}

// logRateLimitError logs a limiter error where the reply is decided. logger carries the session and
// source address. A refusal is routine and logged at debug; a limiter failure is an error, and the
// client is told to retry later.
func logRateLimitError(ctx context.Context, logger *slog.Logger, command string, err error) {
	logger = telemetry.LoggerWithTrace(logger, ctx)
	if rateLimitRefused(err) {
		logger.Debug("smtp mta rate limit refused", "command", command, "err", err)
		return
	}
	logger.Error("smtp mta rate limiter unavailable; answered with a temporary failure",
		"command", command, "reason", reasonRateLimiterUnavailable, "err", err)
}

// rcptRateLimitRejection records and logs a limiter error at RCPT, and returns the command reason
// and the reply. DATA leaves logging to its failure log, which carries the support reference.
func (s *session) rcptRateLimitRejection(ctx context.Context, span trace.Span, refusedReason string, err error) (string, error) {
	recordSpanError(span, err)
	logRateLimitError(ctx, s.logger, "RCPT", err)
	return rateLimitReason(err, refusedReason), smtpRateLimitCommandError(err)
}

func smtpMessageTooLargeError() *ravenserver.SMTPError {
	return &ravenserver.SMTPError{
		Code:         552,
		EnhancedCode: ravenserver.EnhancedCode{5, 3, 4},
		Message:      "message size exceeds configured limit",
	}
}

func smtpTooManyRecipientsError() *ravenserver.SMTPError {
	return &ravenserver.SMTPError{
		Code:         452,
		EnhancedCode: ravenserver.EnhancedCode{4, 5, 3},
		Message:      "too many recipients",
	}
}

func (s *session) sourceIP() string {
	return telemetry.HostFromAddr(remoteAddr(s.conn))
}

func (s *session) rateLimitsEnabled() bool {
	return s != nil && s.limits != nil && s.limitCfg.Enabled
}

func (s *session) applyRateLimit(ctx context.Context, buckets []rateLimitBucket) error {
	reservation, err := s.reserveRateLimit(ctx, buckets)
	if err != nil {
		return err
	}
	return reservation.Release(ctx)
}

func (s *session) reserveRateLimit(ctx context.Context, buckets []rateLimitBucket) (rateLimitReservation, error) {
	if !s.rateLimitsEnabled() {
		return noopRateLimitReservation{}, nil
	}
	return s.limits.Reserve(ctx, buckets)
}

func (s *session) checkRecipientLimit() error {
	if !s.rateLimitsEnabled() {
		return nil
	}
	if s.limitCfg.MaxRecipientsPerMessage > 0 && len(s.acceptedRecipients)+1 > s.limitCfg.MaxRecipientsPerMessage {
		return smtpTooManyRecipientsError()
	}
	return nil
}

func (s *session) reserveDataAdmission(ctx context.Context) (rateLimitReservation, error) {
	if !s.rateLimitsEnabled() {
		return noopRateLimitReservation{}, nil
	}
	buckets := []rateLimitBucket{
		sourceRateLimitBucket(s.limitCfg, s.sourceIP(), "data", 1),
		{
			Key:             "mta:global:data",
			MaxConcurrency:  s.limitCfg.MaxConcurrentData,
			ConcurrencyCost: 1,
		},
	}
	scopes := scopesForRecipients(s.acceptedRecipients)
	globalPolicyAdded := false
	for _, scope := range scopes {
		policies, err := s.scopedRateLimitPolicies(ctx, scope.ListenerID)
		if err != nil {
			return nil, err
		}
		if !globalPolicyAdded {
			buckets = append(buckets, rateLimitBucket{
				Key:             "mta:global:policy_concurrency",
				MaxConcurrency:  policies.Global.MaxConcurrency,
				ConcurrencyCost: 1,
			})
			globalPolicyAdded = true
		}
		buckets = append(buckets, tenantListenerConcurrencyBuckets(scope, policies)...)
	}
	return s.reserveRateLimit(ctx, buckets)
}

func (s *session) reserveAcceptedRecipient(ctx context.Context, tenantID, listenerID uuid.UUID) error {
	if !s.rateLimitsEnabled() {
		return nil
	}
	policies, err := s.scopedRateLimitPolicies(ctx, listenerID)
	if err != nil {
		return err
	}
	scope := rateLimitScope{TenantID: tenantID, ListenerID: listenerID}
	return s.applyRateLimit(ctx, policyTokenBuckets(scope, policies, "recipient", 1, 0))
}

func (s *session) reserveMessageAndTasks(ctx context.Context, taskCountsByListener map[uuid.UUID]int) (rateLimitReservation, error) {
	return s.reserveMessageAndTasksForScopes(ctx, scopesForRecipients(s.acceptedRecipients), taskCountsByListener)
}

func (s *session) reserveMessageAndTasksForScopes(ctx context.Context, scopes []rateLimitScope, taskCountsByListener map[uuid.UUID]int) (rateLimitReservation, error) {
	if !s.rateLimitsEnabled() {
		return noopRateLimitReservation{}, nil
	}
	if len(scopes) == 0 {
		policy, err := s.globalRateLimitPolicy(ctx)
		if err != nil {
			return nil, err
		}
		return s.reserveRateLimit(ctx, []rateLimitBucket{
			policyBucket("mta:global:message", policy.MessageRatePerMinute, policy.Burst, 1),
		})
	}

	totalTasks := 0
	for _, count := range taskCountsByListener {
		totalTasks += count
	}
	buckets := make([]rateLimitBucket, 0, 2+len(scopes)*4)
	globalPolicyAdded := false
	for _, scope := range scopes {
		policies, err := s.scopedRateLimitPolicies(ctx, scope.ListenerID)
		if err != nil {
			return nil, err
		}
		if !globalPolicyAdded {
			buckets = append(buckets, policyBucket("mta:global:message", policies.Global.MessageRatePerMinute, policies.Global.Burst, 1))
			if totalTasks > 0 {
				buckets = append(buckets, policyBucket("mta:global:task", policies.Global.TaskRatePerMinute, policies.Global.Burst, totalTasks))
			}
			globalPolicyAdded = true
		}
		buckets = append(buckets,
			policyBucket("mta:tenant:"+scope.TenantID.String()+":message", policies.Tenant.MessageRatePerMinute, policies.Tenant.Burst, 1),
			policyBucket("mta:listener:"+scope.ListenerID.String()+":message", policies.Listener.MessageRatePerMinute, policies.Listener.Burst, 1),
		)
		taskCost := taskCountsByListener[scope.ListenerID]
		if taskCost > 0 {
			buckets = append(buckets,
				policyBucket("mta:tenant:"+scope.TenantID.String()+":task", policies.Tenant.TaskRatePerMinute, policies.Tenant.Burst, taskCost),
				policyBucket("mta:listener:"+scope.ListenerID.String()+":task", policies.Listener.TaskRatePerMinute, policies.Listener.Burst, taskCost),
			)
		}
	}
	return s.reserveRateLimit(ctx, buckets)
}

func (s *session) reserveAutoReplyRateLimit(ctx context.Context, tenantID uuid.UUID, result autoReplyBuildResult) (pendingRateLimitReservation, error) {
	limits := s.limitCfg.AutoReply
	if !s.rateLimitsEnabled() || !limits.Enabled {
		return nil, nil
	}
	burst := limits.Burst
	buckets := []rateLimitBucket{
		policyBucket("mta:auto-reply:tenant:"+tenantID.String(), limits.TenantRatePerMinute, burst, 1),
		policyBucket("mta:auto-reply:template:"+tenantID.String()+":"+rateLimitKeyHash(result.templateRef), limits.TemplateRatePerMinute, burst, 1),
		policyBucket("mta:auto-reply:sender:"+tenantID.String()+":"+rateLimitKeyHash(result.senderAddress), limits.SenderRatePerMinute, burst, 1),
	}
	if limits.RecipientCooldownSeconds > 0 {
		cooldown := time.Duration(limits.RecipientCooldownSeconds) * time.Second
		buckets = append(buckets, rateLimitBucket{
			Key:           "mta:auto-reply:recipient:" + tenantID.String() + ":" + rateLimitKeyHash(result.recipientAddress),
			RatePerMinute: time.Minute.Seconds() / cooldown.Seconds(),
			Burst:         1,
			TokenCost:     1,
			StateTTL:      cooldown,
		})
	}
	pendingLimiter, ok := s.limits.(ratelimit.PendingLimiter)
	if !ok {
		return nil, fmt.Errorf("smtp mta rate limiter does not support pending reservations")
	}
	return pendingLimiter.ReservePending(ctx, buckets)
}

func rateLimitKeyHash(value string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(value))))
	return fmt.Sprintf("%x", sum[:16])
}

func (s *session) scopedRateLimitPolicies(ctx context.Context, listenerID uuid.UUID) (mtaScopedRateLimitPolicies, error) {
	if s.policies == nil {
		policy := s.limitCfg.DefaultPolicy
		return mtaScopedRateLimitPolicies{
			Global:          policy,
			Tenant:          policy,
			Listener:        policy,
			EffectiveSource: "default",
		}, nil
	}
	return s.policies.PoliciesForListener(ctx, listenerID)
}

func (s *session) globalRateLimitPolicy(ctx context.Context) (config.SMTPMTARateLimitPolicy, error) {
	if s.policies == nil {
		return s.limitCfg.DefaultPolicy, nil
	}
	return s.policies.GlobalPolicy(ctx)
}

func scopesForRecipients(recipients []acceptedRecipient) []rateLimitScope {
	if len(recipients) == 0 {
		return nil
	}
	seen := make(map[uuid.UUID]rateLimitScope)
	for _, recipient := range recipients {
		if recipient.feedback || recipient.route.MtaListenerID == uuid.Nil() || recipient.route.TenantID == uuid.Nil() {
			continue
		}
		seen[recipient.route.MtaListenerID] = rateLimitScope{
			TenantID:   recipient.route.TenantID,
			ListenerID: recipient.route.MtaListenerID,
		}
	}
	scopes := make([]rateLimitScope, 0, len(seen))
	for _, scope := range seen {
		scopes = append(scopes, scope)
	}
	return scopes
}

func tenantListenerConcurrencyBuckets(scope rateLimitScope, policies mtaScopedRateLimitPolicies) []rateLimitBucket {
	return []rateLimitBucket{
		{
			Key:             "mta:tenant:" + scope.TenantID.String() + ":policy_concurrency",
			MaxConcurrency:  policies.Tenant.MaxConcurrency,
			ConcurrencyCost: 1,
		},
		{
			Key:             "mta:listener:" + scope.ListenerID.String() + ":policy_concurrency",
			MaxConcurrency:  policies.Listener.MaxConcurrency,
			ConcurrencyCost: 1,
		},
	}
}

func policyTokenBuckets(scope rateLimitScope, policies mtaScopedRateLimitPolicies, kind string, listenerCost, globalCost int) []rateLimitBucket {
	if globalCost <= 0 {
		globalCost = listenerCost
	}
	switch kind {
	case "message":
		return []rateLimitBucket{
			policyBucket("mta:global:message", policies.Global.MessageRatePerMinute, policies.Global.Burst, globalCost),
			policyBucket("mta:tenant:"+scope.TenantID.String()+":message", policies.Tenant.MessageRatePerMinute, policies.Tenant.Burst, listenerCost),
			policyBucket("mta:listener:"+scope.ListenerID.String()+":message", policies.Listener.MessageRatePerMinute, policies.Listener.Burst, listenerCost),
		}
	case "task":
		return []rateLimitBucket{
			policyBucket("mta:global:task", policies.Global.TaskRatePerMinute, policies.Global.Burst, globalCost),
			policyBucket("mta:tenant:"+scope.TenantID.String()+":task", policies.Tenant.TaskRatePerMinute, policies.Tenant.Burst, listenerCost),
			policyBucket("mta:listener:"+scope.ListenerID.String()+":task", policies.Listener.TaskRatePerMinute, policies.Listener.Burst, listenerCost),
		}
	default:
		return []rateLimitBucket{
			policyBucket("mta:global:recipient", policies.Global.RecipientRatePerMinute, policies.Global.Burst, globalCost),
			policyBucket("mta:tenant:"+scope.TenantID.String()+":recipient", policies.Tenant.RecipientRatePerMinute, policies.Tenant.Burst, listenerCost),
			policyBucket("mta:listener:"+scope.ListenerID.String()+":recipient", policies.Listener.RecipientRatePerMinute, policies.Listener.Burst, listenerCost),
		}
	}
}

func policyBucket(key string, ratePerMinute float64, burst, tokenCost int) rateLimitBucket {
	return rateLimitBucket{
		Key:           key,
		RatePerMinute: ratePerMinute,
		Burst:         burst,
		TokenCost:     tokenCost,
	}
}

func sourceRateLimitBucket(cfg config.SMTPMTARateLimits, sourceIP, kind string, concurrencyCost int) rateLimitBucket {
	sourceIP = strings.TrimSpace(sourceIP)
	if sourceIP == "" {
		sourceIP = "unknown"
	}
	key := fmt.Sprintf("mta:source:%s:%s", sourceIP, kind)
	switch kind {
	case "rcpt":
		return rateLimitBucket{
			Key:             key,
			RatePerMinute:   cfg.Source.RecipientRatePerMinute,
			Burst:           cfg.Source.Burst,
			TokenCost:       1,
			MaxConcurrency:  cfg.Source.MaxConcurrency,
			ConcurrencyCost: concurrencyCost,
		}
	case "invalid_recipient":
		return rateLimitBucket{
			Key:           key,
			RatePerMinute: cfg.Source.InvalidRecipientRatePerMinute,
			Burst:         cfg.Source.InvalidRecipientBurst,
			TokenCost:     1,
		}
	case "data":
		return rateLimitBucket{
			Key:             key,
			RatePerMinute:   cfg.Source.DataRatePerMinute,
			Burst:           cfg.Source.Burst,
			TokenCost:       1,
			MaxConcurrency:  cfg.Source.MaxConcurrency,
			ConcurrencyCost: concurrencyCost,
		}
	default:
		return rateLimitBucket{
			Key:             key,
			RatePerMinute:   cfg.Source.SessionRatePerMinute,
			Burst:           cfg.Source.Burst,
			TokenCost:       1,
			MaxConcurrency:  cfg.Source.MaxConcurrency,
			ConcurrencyCost: concurrencyCost,
		}
	}
}
