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

	"github.com/jackc/pgx/v5"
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

// TestDomainDNSDeprovisionDriverLeavesADomainThatSendsAgain checks the second guard on switching
// sending off and on: a removal queued by switching it off leaves a domain that sends again alone,
// and still removes everything once the domain is deleted or still does not send.
func TestDomainDNSDeprovisionDriverLeavesADomainThatSendsAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		domain  db.Domain
		err     error
		removed bool
	}{
		"sending again":     {domain: db.Domain{SendingEnabled: true}},
		"still not sending": {domain: db.Domain{SendingEnabled: false}, removed: true},
		"deleted meanwhile": {err: pgx.ErrNoRows, removed: true},
	} {
		t.Run(name, func(t *testing.T) {
			queries := dbmocks.NewMockQuerier(t)
			tenantID, domainID := uuid.New(), uuid.New()
			payload, err := json.Marshal(reconcile.DomainDNSDeprovisionPayload{
				DomainID: domainID.String(), TenantID: tenantID.String(), DomainName: "example.com",
				VerificationToken: "tok123", SendingDisabled: true,
			})
			require.NoError(t, err)
			queries.EXPECT().GetDomain(mock.Anything, domainID).Return(tc.domain, tc.err).Once()
			if tc.removed {
				queries.EXPECT().CreateAuditLog(mock.Anything, mock.Anything).Return(db.AuditLog{}, nil).Once()
			}
			dnsStore, keyStore := &fakeDomainDNSCleanupStore{}, &fakeDomainKeyCleanupStore{}
			driver := &domainDNSDeprovisionDriver{logger: slog.New(slog.DiscardHandler), queries: queries, dnsStore: dnsStore, keyStore: keyStore}

			require.NoError(t, driver.ProcessJob(t.Context(), db.WorkflowJob{JobType: reconcile.JobTypeDomainDNSDeprovision, Payload: payload}))
			if tc.removed {
				assert.Equal(t, []string{"tok123"}, dnsStore.deletedTokens)
				assert.Equal(t, domainID, keyStore.deletedDomainID)
				return
			}
			assert.Empty(t, dnsStore.deletedTokens, "the records of a domain that sends are kept")
			assert.Empty(t, keyStore.deletedDomainIDs)
		})
	}
}
