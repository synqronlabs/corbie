// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/postgres/gen/mocks"
	"corbie.sh/systemmail"
)

func schedulerMailSettings() PlatformMailSettings {
	return PlatformMailSettings{
		Enabled:          true,
		SupportAddress:   "support@example.test",
		SiteBaseURL:      "https://corbie.com",
		DashboardBaseURL: "https://app.corbie.com",
	}
}

func TestDomainStatusNoticeKind(t *testing.T) {
	for _, testCase := range []struct {
		prior, next string
		want        systemmail.Kind
		ok          bool
	}{
		{"pending", "verified", systemmail.KindDomainVerified, true},
		{"", "verified", systemmail.KindDomainVerified, true},
		{"verified", "suspended", systemmail.KindDomainSuspended, true},
		{"suspended", "verified", systemmail.KindDomainReverified, true},
		{"verified", "verified", "", false},
		{"pending", "pending", "", false},
	} {
		kind, ok := domainStatusNoticeKind(testCase.prior, testCase.next)
		require.Equal(t, testCase.ok, ok, "%s -> %s", testCase.prior, testCase.next)
		if testCase.ok {
			require.Equal(t, testCase.want, kind)
		}
	}
}

func TestSchedulerQueuesDomainVerificationNotice(t *testing.T) {
	tenantID := uuid.MustParse("01a15880-4788-70da-ab78-5abaad0445c0")
	domainID := uuid.MustParse("01a15880-4788-70da-ab78-5abaad0445c1")
	owner := "owner@example.test"
	queries := mocks.NewMockQuerier(t)
	var captured db.EnqueueSystemMailJobParams

	queries.EXPECT().ListActiveWorkspaceOwnerEmails(mock.Anything, tenantID).Return([]db.ListActiveWorkspaceOwnerEmailsRow{{UserID: uuid.New(), Email: owner}}, nil).Once()
	queries.EXPECT().EnqueueSystemMailJob(mock.Anything, mock.MatchedBy(func(params db.EnqueueSystemMailJobParams) bool {
		captured = params
		return true
	})).Return(db.SystemMailJob{}, nil).Once()

	domain := db.Domain{ID: domainID, TenantID: tenantID, DomainName: "northwind.example", Status: new("pending")}
	result := dnsVerificationResult{SPFVerified: true, DKIMActiveVerified: true, DKIMStagingVerified: true, DKIMVerified: true, DMARCVerified: true, Status: "verified"}
	require.NoError(t, enqueueDomainStatusNotice(context.Background(), queries, schedulerMailSettings(), domain, "pending", "verified", result, time.Now().UTC()))

	require.Equal(t, string(systemmail.KindDomainVerified), captured.Kind)
	require.Equal(t, "owner@example.test", captured.Recipient)
	var message systemmail.DomainVerifiedMessage
	require.NoError(t, json.Unmarshal(captured.Payload, &message))
	require.Equal(t, "northwind.example", message.DomainName)
}

func TestSchedulerSkipsNoticeWhenNoOwnerAddress(t *testing.T) {
	tenantID := uuid.MustParse("01a15880-4788-70da-ab78-5abaad0445c2")
	queries := mocks.NewMockQuerier(t)
	queries.EXPECT().ListActiveWorkspaceOwnerEmails(mock.Anything, tenantID).Return(nil, nil).Once()

	domain := db.Domain{ID: uuid.New(), TenantID: tenantID, DomainName: "northwind.example"}
	result := dnsVerificationResult{SPFVerified: true, DKIMVerified: true, Status: "verified"}
	require.NoError(t, enqueueDomainStatusNotice(context.Background(), queries, schedulerMailSettings(), domain, "pending", "verified", result, time.Now().UTC()))
}

func TestSchedulerQueuesOneNoticePerOwner(t *testing.T) {
	tenantID := uuid.MustParse("01a15880-4788-70da-ab78-5abaad0445c4")
	domainID := uuid.MustParse("01a15880-4788-70da-ab78-5abaad0445c5")
	firstOwner, secondOwner := uuid.New(), uuid.New()
	queries := mocks.NewMockQuerier(t)
	var dedupeKeys []string

	queries.EXPECT().ListActiveWorkspaceOwnerEmails(mock.Anything, tenantID).Return([]db.ListActiveWorkspaceOwnerEmailsRow{
		{UserID: firstOwner, Email: "first@example.test"},
		{UserID: secondOwner, Email: "second@example.test"},
	}, nil).Once()
	queries.EXPECT().EnqueueSystemMailJob(mock.Anything, mock.MatchedBy(func(params db.EnqueueSystemMailJobParams) bool {
		dedupeKeys = append(dedupeKeys, params.DedupeKey)
		return true
	})).Return(db.SystemMailJob{}, nil).Twice()

	domain := db.Domain{ID: domainID, TenantID: tenantID, DomainName: "northwind.example", Status: new("pending")}
	result := dnsVerificationResult{SPFVerified: true, DKIMActiveVerified: true, DKIMStagingVerified: true, DKIMVerified: true, DMARCVerified: true, Status: "verified"}
	require.NoError(t, enqueueDomainStatusNotice(context.Background(), queries, schedulerMailSettings(), domain, "pending", "verified", result, time.Now().UTC()))

	require.Len(t, dedupeKeys, 2)
	assert.NotEqual(t, dedupeKeys[0], dedupeKeys[1])
	prefix := string(systemmail.KindDomainVerified) + ":" + domainID.String() + ":"
	for i, owner := range []uuid.UUID{firstOwner, secondOwner} {
		assert.True(t, strings.HasPrefix(dedupeKeys[i], prefix), "dedupe key %q", dedupeKeys[i])
		assert.True(t, strings.HasSuffix(dedupeKeys[i], ":"+owner.String()), "dedupe key %q", dedupeKeys[i])
	}
}

func TestSchedulerQueuesRemainingOwnersWhenOneIsAlreadyScheduled(t *testing.T) {
	tenantID := uuid.MustParse("01a15880-4788-70da-ab78-5abaad0445c6")
	domainID := uuid.MustParse("01a15880-4788-70da-ab78-5abaad0445c7")
	queries := mocks.NewMockQuerier(t)

	queries.EXPECT().ListActiveWorkspaceOwnerEmails(mock.Anything, tenantID).Return([]db.ListActiveWorkspaceOwnerEmailsRow{
		{UserID: uuid.New(), Email: "scheduled@example.test"},
		{UserID: uuid.New(), Email: "queued@example.test"},
	}, nil).Once()
	queries.EXPECT().EnqueueSystemMailJob(mock.Anything, mock.MatchedBy(func(params db.EnqueueSystemMailJobParams) bool {
		return params.Recipient == "scheduled@example.test"
	})).Return(db.SystemMailJob{}, pgx.ErrNoRows).Once()
	queries.EXPECT().EnqueueSystemMailJob(mock.Anything, mock.MatchedBy(func(params db.EnqueueSystemMailJobParams) bool {
		return params.Recipient == "queued@example.test"
	})).Return(db.SystemMailJob{}, nil).Once()

	domain := db.Domain{ID: domainID, TenantID: tenantID, DomainName: "northwind.example", Status: new("pending")}
	result := dnsVerificationResult{SPFVerified: true, DKIMActiveVerified: true, DKIMStagingVerified: true, DKIMVerified: true, DMARCVerified: true, Status: "verified"}
	require.NoError(t, enqueueDomainStatusNotice(context.Background(), queries, schedulerMailSettings(), domain, "pending", "verified", result, time.Now().UTC()))
}
