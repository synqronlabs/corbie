// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/mail"

	"corbie.sh/config"
	"corbie.sh/ratelimit"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func TestAutomatedMessageSuppressionReason(t *testing.T) {
	tests := []struct {
		name    string
		headers mail.Headers
		want    string
	}{
		{name: "ordinary message"},
		{name: "explicit human submission", headers: mail.Headers{{Name: "Auto-Submitted", Value: "no"}}},
		{name: "automatic response", headers: mail.Headers{{Name: "Auto-Submitted", Value: "auto-replied"}}, want: "auto_submitted"},
		{name: "later automatic header", headers: mail.Headers{{Name: "Auto-Submitted", Value: "no"}, {Name: "Auto-Submitted", Value: "auto-generated"}}, want: "auto_submitted"},
		{name: "microsoft suppression", headers: mail.Headers{{Name: "X-Auto-Response-Suppress", Value: "DR, AutoReply"}}, want: "auto_response_suppress"},
		{name: "bulk precedence", headers: mail.Headers{{Name: "Precedence", Value: "bulk"}}, want: "bulk_or_list_message"},
		{name: "mailing list", headers: mail.Headers{{Name: "List-Id", Value: "Example list <list.example>"}}, want: "mailing_list_message"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, automatedMessageSuppressionReason(test.headers))
		})
	}
}

func TestMailboxesEqual(t *testing.T) {
	assert.True(t, mailboxesEqual("Support <USER@Example.COM>", "user@example.com"))
	assert.False(t, mailboxesEqual("other@example.com", "user@example.com"))
	assert.False(t, mailboxesEqual("not a mailbox", "user@example.com"))
}

func TestResolveExactAutoReplySendingDomainDoesNotUseParent(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	tenantID := uuid.New()
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID: tenantID, DomainName: "mail.example.com",
	}).Return(db.Domain{}, pgx.ErrNoRows).Once()

	_, err := resolveExactAutoReplySendingDomain(context.Background(), queries, tenantID, "mail.example.com")
	require.Error(t, err)
	assert.ErrorContains(t, err, "exact sending domain")
}

func TestResolveExactAutoReplySendingDomainRejectsInboundOnlyDomain(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	tenantID := uuid.New()
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID: tenantID, DomainName: "mail.example.com",
	}).Return(db.Domain{TenantID: tenantID, DomainName: "mail.example.com"}, nil).Once()

	_, err := resolveExactAutoReplySendingDomain(context.Background(), queries, tenantID, "mail.example.com")

	require.Error(t, err)
	assert.ErrorContains(t, err, "not enabled for outbound sending")
}

func TestAutoReplyRecipientCooldownUsesMTAAdmissionLimiter(t *testing.T) {
	limiter := ratelimit.NewMemoryLimiter(time.Minute)
	sess := &session{
		limits: limiter,
		limitCfg: config.SMTPMTARateLimits{
			Enabled: true,
			AutoReply: config.SMTPMTAAutoReplyLimits{
				Enabled: true, TenantRatePerMinute: 100, TemplateRatePerMinute: 100,
				SenderRatePerMinute: 100, Burst: 10, RecipientCooldownSeconds: 3600,
			},
		},
	}
	result := autoReplyBuildResult{
		templateRef: "support", senderAddress: "support@example.com", recipientAddress: "sender@example.net",
	}

	first, err := sess.reserveAutoReplyRateLimit(context.Background(), uuid.New(), result)
	require.NoError(t, err)
	require.NoError(t, first.Commit(context.Background()))
	second, err := sess.reserveAutoReplyRateLimit(context.Background(), uuid.New(), result)
	// A different tenant gets an independent cooldown.
	require.NoError(t, err)
	require.NoError(t, second.Commit(context.Background()))

	tenantID := uuid.New()
	reservation, err := sess.reserveAutoReplyRateLimit(context.Background(), tenantID, result)
	require.NoError(t, err)
	require.NoError(t, reservation.Commit(context.Background()))
	_, err = sess.reserveAutoReplyRateLimit(context.Background(), tenantID, result)
	require.Error(t, err)
	assert.ErrorIs(t, err, ratelimit.ErrLimited)
}

func TestAutoReplyRateLimitReservationRollsBack(t *testing.T) {
	limiter := ratelimit.NewMemoryLimiter(time.Minute)
	sess := &session{
		limits: limiter,
		limitCfg: config.SMTPMTARateLimits{Enabled: true, AutoReply: config.SMTPMTAAutoReplyLimits{
			Enabled: true, TenantRatePerMinute: 100, TemplateRatePerMinute: 100,
			SenderRatePerMinute: 100, Burst: 10, RecipientCooldownSeconds: 3600,
		}},
	}
	tenantID := uuid.New()
	result := autoReplyBuildResult{
		templateRef: "support", senderAddress: "support@example.com", recipientAddress: "sender@example.net",
	}

	reservation, err := sess.reserveAutoReplyRateLimit(context.Background(), tenantID, result)
	require.NoError(t, err)
	require.NoError(t, reservation.Release(context.Background()))

	retry, err := sess.reserveAutoReplyRateLimit(context.Background(), tenantID, result)
	require.NoError(t, err)
	require.NoError(t, retry.Commit(context.Background()))
}
