// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/dns"
	reconcile "corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

type fakeDomainDNSCleanupStore struct {
	deletedTokens []string
	deleteErr     error
}

func (s *fakeDomainDNSCleanupStore) PublishSendingDomain(context.Context, dns.SendingDomainRecords) error {
	return nil
}

func (s *fakeDomainDNSCleanupStore) DeleteSendingDomain(_ context.Context, token string) error {
	s.deletedTokens = append(s.deletedTokens, token)
	return s.deleteErr
}

type fakeDomainKeyCleanupStore struct {
	deletedTenantID  uuid.UUID
	deletedDomainID  uuid.UUID
	deletedTenantIDs []uuid.UUID
	deletedDomainIDs []uuid.UUID
	deleteErr        error
}

func (s *fakeDomainKeyCleanupStore) DeleteDKIMKeys(_ context.Context, tenantID uuid.UUID, domainID uuid.UUID) error {
	s.deletedTenantID = tenantID
	s.deletedDomainID = domainID
	s.deletedTenantIDs = append(s.deletedTenantIDs, tenantID)
	s.deletedDomainIDs = append(s.deletedDomainIDs, domainID)
	return s.deleteErr
}

func TestDomainDNSDeprovisionDriverProcessJobDeletesExternalState(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	tenantID := uuid.New()
	domainID := uuid.New()
	payload, err := json.Marshal(reconcile.DomainDNSDeprovisionPayload{
		DomainID:          domainID.String(),
		TenantID:          tenantID.String(),
		DomainName:        "example.com",
		VerificationToken: "tok123",
	})
	require.NoError(t, err)
	dnsStore := &fakeDomainDNSCleanupStore{}
	keyStore := &fakeDomainKeyCleanupStore{}

	queries.EXPECT().CreateAuditLog(mock.Anything, mock.MatchedBy(func(arg db.CreateAuditLogParams) bool {
		return arg.TenantID != nil &&
			*arg.TenantID == tenantID &&
			arg.ActorID == "scheduler" &&
			arg.ActorKind == "system" &&
			arg.Action == "domain.dns.deprovision" &&
			arg.ResourceType == reconcile.ResourceTypeDomain &&
			arg.ResourceID != nil && *arg.ResourceID == domainID.String() &&
			arg.Status == "success"
	})).Return(db.AuditLog{}, nil).Once()

	driver := &domainDNSDeprovisionDriver{
		logger:   slog.New(slog.DiscardHandler),
		queries:  queries,
		dnsStore: dnsStore,
		keyStore: keyStore,
	}

	err = driver.ProcessJob(t.Context(), db.WorkflowJob{
		JobType: reconcile.JobTypeDomainDNSDeprovision,
		Payload: payload,
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"tok123"}, dnsStore.deletedTokens)
	assert.Equal(t, tenantID, keyStore.deletedTenantID)
	assert.Equal(t, domainID, keyStore.deletedDomainID)
}

func TestDomainDNSDeprovisionDriverProcessJobRetriesCleanupFailure(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	tenantID := uuid.New()
	domainID := uuid.New()
	payload, err := json.Marshal(reconcile.DomainDNSDeprovisionPayload{
		DomainID:          domainID.String(),
		TenantID:          tenantID.String(),
		DomainName:        "example.com",
		VerificationToken: "tok123",
	})
	require.NoError(t, err)
	dnsStore := &fakeDomainDNSCleanupStore{deleteErr: errors.New("etcd down")}

	driver := &domainDNSDeprovisionDriver{
		logger:   slog.New(slog.DiscardHandler),
		queries:  queries,
		dnsStore: dnsStore,
		keyStore: &fakeDomainKeyCleanupStore{},
	}

	err = driver.ProcessJob(t.Context(), db.WorkflowJob{
		JobType: reconcile.JobTypeDomainDNSDeprovision,
		Payload: payload,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "delete platform DNS records")
	assert.Equal(t, []string{"tok123"}, dnsStore.deletedTokens)
}
