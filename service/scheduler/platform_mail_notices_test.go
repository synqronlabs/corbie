package scheduler

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/postgres/gen/mocks"
	platformmail "corbie.sh/systemmail"
)

func schedulerMailSettings() PlatformMailSettings {
	return PlatformMailSettings{
		Enabled:          true,
		SupportAddress:   "support@example.test",
		SiteBaseURL:      "https://mxraven.com",
		DashboardBaseURL: "https://app.mxraven.com",
	}
}

func TestDomainStatusNoticeKind(t *testing.T) {
	for _, testCase := range []struct {
		prior, next string
		want        platformmail.Kind
		ok          bool
	}{
		{"pending", "verified", platformmail.KindDomainVerified, true},
		{"", "verified", platformmail.KindDomainVerified, true},
		{"verified", "suspended", platformmail.KindDomainSuspended, true},
		{"suspended", "verified", platformmail.KindDomainReverified, true},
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
	var captured db.EnqueuePlatformMailJobParams

	queries.EXPECT().GetTenantIdentityState(mock.Anything, tenantID).Return(db.TenantIdentityState{TenantID: tenantID, AccountOwnerEmail: &owner}, nil).Once()
	queries.EXPECT().EnqueuePlatformMailJob(mock.Anything, mock.MatchedBy(func(params db.EnqueuePlatformMailJobParams) bool {
		captured = params
		return true
	})).Return(db.PlatformMailJob{}, nil).Once()

	domain := db.Domain{ID: domainID, TenantID: tenantID, DomainName: "northwind.example", Status: ptr("pending")}
	result := dnsVerificationResult{SPFVerified: true, DKIMMXR1Verified: true, DKIMMXR2Verified: true, DKIMVerified: true, DMARCVerified: true, Status: "verified"}
	require.NoError(t, enqueueDomainStatusNotice(context.Background(), queries, schedulerMailSettings(), domain, "pending", "verified", result, time.Now().UTC()))

	require.Equal(t, string(platformmail.KindDomainVerified), captured.Kind)
	require.Equal(t, "owner@example.test", captured.Recipient)
	var message platformmail.DomainVerifiedMessage
	require.NoError(t, json.Unmarshal(captured.Payload, &message))
	require.Equal(t, "northwind.example", message.DomainName)
}

func TestSchedulerSkipsNoticeWhenNoOwnerAddress(t *testing.T) {
	tenantID := uuid.MustParse("01a15880-4788-70da-ab78-5abaad0445c2")
	queries := mocks.NewMockQuerier(t)
	queries.EXPECT().GetTenantIdentityState(mock.Anything, tenantID).Return(db.TenantIdentityState{TenantID: tenantID}, nil).Once()

	domain := db.Domain{ID: uuid.New(), TenantID: tenantID, DomainName: "northwind.example"}
	result := dnsVerificationResult{SPFVerified: true, DKIMVerified: true, Status: "verified"}
	require.NoError(t, enqueueDomainStatusNotice(context.Background(), queries, schedulerMailSettings(), domain, "pending", "verified", result, time.Now().UTC()))
}

func ptr(value string) *string { return &value }
