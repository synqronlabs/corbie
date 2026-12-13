// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
	"corbie.sh/ratelimit"
	db "corbie.sh/store/postgres/gen"
)

type recordingAdmissionLimiter struct {
	buckets []rateLimitBucket
}

type rejectingAdmissionLimiter struct {
	err error
}

func (l *recordingAdmissionLimiter) Reserve(_ context.Context, buckets []ratelimit.Bucket) (ratelimit.Reservation, error) {
	l.buckets = append([]rateLimitBucket(nil), buckets...)
	return noopRateLimitReservation{}, nil
}

func (*recordingAdmissionLimiter) Ping(context.Context) error { return nil }
func (*recordingAdmissionLimiter) Close()                     {}

func (l *rejectingAdmissionLimiter) Reserve(context.Context, []ratelimit.Bucket) (ratelimit.Reservation, error) {
	return nil, l.err
}

func (*rejectingAdmissionLimiter) Ping(context.Context) error { return nil }
func (*rejectingAdmissionLimiter) Close()                     {}

func TestMemoryAdmissionLimiterDeniesWhenTokenBucketEmpty(t *testing.T) {
	limiter := newMemoryAdmissionLimiter(time.Minute)
	ctx := context.Background()
	bucket := rateLimitBucket{
		Key:           "test:tokens",
		RatePerMinute: 1,
		Burst:         1,
		TokenCost:     1,
	}

	reservation, err := limiter.Reserve(ctx, []rateLimitBucket{bucket})
	require.NoError(t, err)
	require.NoError(t, reservation.Release(ctx))

	_, err = limiter.Reserve(ctx, []rateLimitBucket{bucket})
	require.Error(t, err)
	assert.ErrorIs(t, err, errRateLimited)
}

func TestMemoryAdmissionLimiterReleasesConcurrency(t *testing.T) {
	limiter := newMemoryAdmissionLimiter(time.Minute)
	ctx := context.Background()
	bucket := rateLimitBucket{
		Key:             "test:concurrency",
		MaxConcurrency:  1,
		ConcurrencyCost: 1,
	}

	reservation, err := limiter.Reserve(ctx, []rateLimitBucket{bucket})
	require.NoError(t, err)

	_, err = limiter.Reserve(ctx, []rateLimitBucket{bucket})
	require.Error(t, err)
	require.ErrorIs(t, err, errRateLimited)

	require.NoError(t, reservation.Release(ctx))
	_, err = limiter.Reserve(ctx, []rateLimitBucket{bucket})
	require.NoError(t, err)
}

func TestReserveMessageAndTasksForExplicitSRSScopes(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	limiter := &recordingAdmissionLimiter{}
	policy := config.SMTPMTARateLimitPolicy{
		MessageRatePerMinute: 100,
		TaskRatePerMinute:    100,
		Burst:                10,
	}
	sess := &session{
		limits:   limiter,
		limitCfg: config.SMTPMTARateLimits{Enabled: true, DefaultPolicy: policy},
	}

	reservation, err := sess.reserveMessageAndTasksForScopes(t.Context(), []rateLimitScope{{
		TenantID: tenantID, ListenerID: listenerID,
	}}, map[uuid.UUID]int{listenerID: 2})
	require.NoError(t, err)
	require.NoError(t, reservation.Release(t.Context()))

	costs := make(map[string]int, len(limiter.buckets))
	for _, bucket := range limiter.buckets {
		costs[bucket.Key] = bucket.TokenCost
	}
	assert.Equal(t, 1, costs["mta:global:message"])
	assert.Equal(t, 2, costs["mta:global:task"])
	assert.Equal(t, 1, costs["mta:tenant:"+tenantID.String()+":message"])
	assert.Equal(t, 2, costs["mta:tenant:"+tenantID.String()+":task"])
	assert.Equal(t, 1, costs["mta:listener:"+listenerID.String()+":message"])
	assert.Equal(t, 2, costs["mta:listener:"+listenerID.String()+":task"])
}

func TestPublishSRSReturnsPreservesRateLimitCause(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	messagePath := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(messagePath, []byte("Subject: delivery status\r\n\r\nreport"), 0o600))

	sess := &session{
		scratchDir: filepath.Dir(messagePath),
		limits:     &rejectingAdmissionLimiter{err: errRateLimited},
		limitCfg: config.SMTPMTARateLimits{
			Enabled: true,
			DefaultPolicy: config.SMTPMTARateLimitPolicy{
				MessageRatePerMinute: 1,
				TaskRatePerMinute:    1,
				Burst:                1,
			},
		},
		acceptedRecipients: []acceptedRecipient{{
			srsReturn: &db.ForwardingSrsRef{
				TenantID:   tenantID,
				ListenerID: listenerID,
			},
		}},
	}

	err := sess.publishSRSReturns(t.Context(), nil, messagePath, nil, time.Now().UTC(), int64(len("report")))
	require.ErrorIs(t, err, errRateLimited)
	assert.False(t, mtaDataFailureNeedsSupportReference(smtpRateLimitCommandError(err), "rate_limited"))
}

func TestPoliciesFromOverrideRowAppliesHierarchy(t *testing.T) {
	defaultPolicy := config.SMTPMTARateLimitPolicy{
		MessageRatePerMinute:   100,
		RecipientRatePerMinute: 200,
		TaskRatePerMinute:      300,
		Burst:                  10,
		MaxConcurrency:         5,
	}
	globalMessageRate := 1000.0
	globalRecipientRate := 2000.0
	globalTaskRate := 3000.0
	globalBurst := int32(20)
	globalConcurrency := int32(10)
	listenerMessageRate := 10.0
	listenerRecipientRate := 20.0
	listenerTaskRate := 30.0
	listenerBurst := int32(2)
	listenerConcurrency := int32(1)

	policies := policiesFromOverrideRow(defaultPolicy, db.GetMTARateLimitOverridesForListenerRow{
		GlobalMessageRatePerMinute:     &globalMessageRate,
		GlobalRecipientRatePerMinute:   &globalRecipientRate,
		GlobalTaskRatePerMinute:        &globalTaskRate,
		GlobalBurst:                    &globalBurst,
		GlobalMaxConcurrency:           &globalConcurrency,
		LimitMessageRatePerMinute:      globalMessageRate,
		LimitRecipientRatePerMinute:    globalRecipientRate,
		LimitTaskRatePerMinute:         globalTaskRate,
		LimitBurst:                     globalBurst,
		LimitMaxConcurrency:            globalConcurrency,
		ListenerMessageRatePerMinute:   &listenerMessageRate,
		ListenerRecipientRatePerMinute: &listenerRecipientRate,
		ListenerTaskRatePerMinute:      &listenerTaskRate,
		ListenerBurst:                  &listenerBurst,
		ListenerMaxConcurrency:         &listenerConcurrency,
	})

	assert.Equal(t, 1000.0, policies.Global.MessageRatePerMinute)
	assert.Equal(t, 1000.0, policies.Tenant.MessageRatePerMinute)
	assert.Equal(t, 10.0, policies.Listener.MessageRatePerMinute)
	assert.Equal(t, "listener", policies.EffectiveSource)
}

func TestPoliciesFromOverrideRowClampsLooserOverrides(t *testing.T) {
	defaultPolicy := config.SMTPMTARateLimitPolicy{
		MessageRatePerMinute:   100,
		RecipientRatePerMinute: 200,
		TaskRatePerMinute:      300,
		Burst:                  10,
		MaxConcurrency:         5,
	}
	tenantMessageRate := 120.0
	tenantRecipientRate := 100.0
	tenantTaskRate := 400.0
	tenantBurst := int32(20)
	tenantConcurrency := int32(3)
	listenerMessageRate := 90.0
	listenerRecipientRate := 150.0
	listenerTaskRate := 250.0
	listenerBurst := int32(2)
	listenerConcurrency := int32(7)

	policies := policiesFromOverrideRow(defaultPolicy, db.GetMTARateLimitOverridesForListenerRow{
		LimitMessageRatePerMinute:      defaultPolicy.MessageRatePerMinute,
		LimitRecipientRatePerMinute:    defaultPolicy.RecipientRatePerMinute,
		LimitTaskRatePerMinute:         defaultPolicy.TaskRatePerMinute,
		LimitBurst:                     int32(defaultPolicy.Burst),
		LimitMaxConcurrency:            int32(defaultPolicy.MaxConcurrency),
		TenantMessageRatePerMinute:     &tenantMessageRate,
		TenantRecipientRatePerMinute:   &tenantRecipientRate,
		TenantTaskRatePerMinute:        &tenantTaskRate,
		TenantBurst:                    &tenantBurst,
		TenantMaxConcurrency:           &tenantConcurrency,
		ListenerMessageRatePerMinute:   &listenerMessageRate,
		ListenerRecipientRatePerMinute: &listenerRecipientRate,
		ListenerTaskRatePerMinute:      &listenerTaskRate,
		ListenerBurst:                  &listenerBurst,
		ListenerMaxConcurrency:         &listenerConcurrency,
	})

	assert.Equal(t, 100.0, policies.Tenant.MessageRatePerMinute)
	assert.Equal(t, 100.0, policies.Tenant.RecipientRatePerMinute)
	assert.Equal(t, 300.0, policies.Tenant.TaskRatePerMinute)
	assert.Equal(t, 10, policies.Tenant.Burst)
	assert.Equal(t, 3, policies.Tenant.MaxConcurrency)
	assert.Equal(t, 90.0, policies.Listener.MessageRatePerMinute)
	assert.Equal(t, 100.0, policies.Listener.RecipientRatePerMinute)
	assert.Equal(t, 250.0, policies.Listener.TaskRatePerMinute)
	assert.Equal(t, 2, policies.Listener.Burst)
	assert.Equal(t, 3, policies.Listener.MaxConcurrency)
	assert.Equal(t, "listener", policies.EffectiveSource)
}

func TestPoliciesFromOverrideRowAppliesGuardrailCeiling(t *testing.T) {
	defaultPolicy := config.SMTPMTARateLimitPolicy{
		MessageRatePerMinute:   100,
		RecipientRatePerMinute: 200,
		TaskRatePerMinute:      300,
		Burst:                  10,
		MaxConcurrency:         5,
	}

	policies := policiesFromOverrideRow(defaultPolicy, db.GetMTARateLimitOverridesForListenerRow{
		LimitMessageRatePerMinute:   75,
		LimitRecipientRatePerMinute: 150,
		LimitTaskRatePerMinute:      250,
		LimitBurst:                  6,
		LimitMaxConcurrency:         3,
	})

	assert.Equal(t, 75.0, policies.Tenant.MessageRatePerMinute)
	assert.Equal(t, 150.0, policies.Tenant.RecipientRatePerMinute)
	assert.Equal(t, 250.0, policies.Tenant.TaskRatePerMinute)
	assert.Equal(t, 6, policies.Tenant.Burst)
	assert.Equal(t, 3, policies.Tenant.MaxConcurrency)
	assert.Equal(t, "guardrail", policies.EffectiveSource)
}
