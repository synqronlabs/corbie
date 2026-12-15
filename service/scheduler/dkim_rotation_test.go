// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/dns"
	reconcile "corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

type fakeDKIMRotationStore struct {
	dueBefore time.Time
	awaiting  []db.Domain
	marked    []db.MarkDomainDKIMRotationPublishedParams
}

func (s *fakeDKIMRotationStore) GetDomainForPublish(_ context.Context, id uuid.UUID) (db.Domain, error) {
	for _, domain := range s.awaiting {
		if domain.ID == id {
			return domain, nil
		}
	}
	return db.Domain{}, pgx.ErrNoRows
}

func (s *fakeDKIMRotationStore) RequestDueDKIMRotations(_ context.Context, dueBefore time.Time) (int64, error) {
	s.dueBefore = dueBefore
	return 0, nil
}

func (s *fakeDKIMRotationStore) ListDomainsAwaitingDKIMRotationKey(context.Context) ([]db.Domain, error) {
	return s.awaiting, nil
}

func (s *fakeDKIMRotationStore) MarkDomainDKIMRotationPublished(_ context.Context, arg db.MarkDomainDKIMRotationPublishedParams) (int64, error) {
	s.marked = append(s.marked, arg)
	return 1, nil
}

type fakeSendingDomainDNSStore struct {
	published []dns.SendingDomainRecords
}

func (s *fakeSendingDomainDNSStore) PublishSendingDomain(_ context.Context, records dns.SendingDomainRecords) error {
	s.published = append(s.published, records)
	return nil
}

func (s *fakeSendingDomainDNSStore) DeleteSendingDomain(context.Context, string) error { return nil }

func TestDKIMRotationRequestsRotationsOlderThanTheInterval(t *testing.T) {
	store := &fakeDKIMRotationStore{}
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	driver := newDKIMRotationDriver(slog.New(slog.DiscardHandler), store, nil, nil, dns.DomainDNSConfig{}, 180*24*time.Hour)
	driver.now = func() time.Time { return now }

	require.NoError(t, driver.Scan(t.Context(), nil))

	assert.Equal(t, now.Add(-180*24*time.Hour), store.dueBefore)
}

func TestDKIMRotationReplacesOnlyTheStandbyKey(t *testing.T) {
	for _, active := range []string{dkimSelector1, dkimSelector2} {
		t.Run("active "+active, func(t *testing.T) {
			s1Key, s1TXT := testDKIMMaterial(t)
			s2Key, s2TXT := testDKIMMaterial(t)
			keys := &fakeDomainKeyProvisioner{keys: map[string]string{"s1_private_key": s1Key, "s2_private_key": s2Key}}
			requested := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
			domain := db.Domain{
				ID: uuid.New(), TenantID: uuid.New(), VerificationToken: "vtoken", SendingEnabled: true,
				DkimActiveSelector: &active, DkimRotationRequestedAt: requested,
			}
			store := &fakeDKIMRotationStore{awaiting: []db.Domain{domain}}
			dnsStore := &fakeSendingDomainDNSStore{}
			driver := newDKIMRotationDriver(slog.New(slog.DiscardHandler), store, keys, dnsStore, dns.DomainDNSConfig{}, 180*24*time.Hour)
			var enqueued []WorkflowEnqueueRequest
			enqueue := func(_ context.Context, req WorkflowEnqueueRequest) error {
				enqueued = append(enqueued, req)
				return nil
			}

			require.NoError(t, driver.Scan(t.Context(), enqueue))
			require.Empty(t, keys.put, "the scan only queues the work")
			require.Len(t, enqueued, 1)
			assert.Equal(t, reconcile.JobTypeDomainDKIMRotate, enqueued[0].JobType)
			require.NoError(t, driver.ProcessJob(t.Context(), workflowJob(t, enqueued[0].Payload)))

			require.Len(t, keys.put, 1)
			put := keys.put[0]
			require.Len(t, dnsStore.published, 1)
			published := dnsStore.published[0]
			if active == dkimSelector1 {
				assert.Equal(t, s1Key, put.Selector1PrivateKeyPEM, "the active key is kept")
				assert.NotEqual(t, s2Key, put.Selector2PrivateKeyPEM, "the standby key is new")
				assert.Equal(t, s1TXT, published.DKIMActive)
				assert.NotEqual(t, s2TXT, published.DKIMStaging)
			} else {
				assert.Equal(t, s2Key, put.Selector2PrivateKeyPEM, "the active key is kept")
				assert.NotEqual(t, s1Key, put.Selector1PrivateKeyPEM, "the standby key is new")
				assert.Equal(t, s2TXT, published.DKIMStaging)
				assert.NotEqual(t, s1TXT, published.DKIMActive)
			}
			assert.Equal(t, "vtoken", published.Token)
			require.Len(t, store.marked, 1)
			assert.Equal(t, db.MarkDomainDKIMRotationPublishedParams{ID: domain.ID, RequestedAt: requested}, store.marked[0])
		})
	}
}

func TestDKIMRotationJobSkipsADomainNoLongerAwaitingAKey(t *testing.T) {
	requested := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
	domains := map[string]db.Domain{
		"already published": {ID: uuid.New(), SendingEnabled: true, DkimRotationRequestedAt: requested, DkimRotationPublishedAt: requested},
		"sending disabled":  {ID: uuid.New(), DkimRotationRequestedAt: requested},
		"not requested":     {ID: uuid.New(), SendingEnabled: true},
	}
	for name, domain := range domains {
		t.Run(name, func(t *testing.T) {
			keys := &fakeDomainKeyProvisioner{}
			store := &fakeDKIMRotationStore{awaiting: []db.Domain{domain}}
			driver := newDKIMRotationDriver(slog.New(slog.DiscardHandler), store, keys, &fakeSendingDomainDNSStore{}, dns.DomainDNSConfig{}, time.Hour)

			require.NoError(t, driver.ProcessJob(t.Context(), workflowJob(t, dkimRotationJobPayload{DomainID: domain.ID.String()})))

			assert.Empty(t, keys.put)
			assert.Empty(t, store.marked)
		})
	}
}

func workflowJob(t *testing.T, payload any) db.WorkflowJob {
	t.Helper()
	encoded, err := json.Marshal(payload)
	require.NoError(t, err)
	return db.WorkflowJob{Payload: encoded}
}

func TestDKIMRotationCompletesOnlyOnceTheStandbyVerifies(t *testing.T) {
	published := pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true}
	active := dkimSelector1
	domain := db.Domain{ID: uuid.New(), TenantID: uuid.New(), DkimActiveSelector: &active, DkimRotationPublishedAt: published}

	queries := dbmocks.NewMockQuerier(t)
	driver := &dnsVerificationDriver{queries: queries}
	require.NoError(t, driver.completeDKIMRotation(t.Context(), domain, dnsVerificationResult{DKIMActiveVerified: true}))

	newActive := dkimSelector2
	queries.EXPECT().CompleteDomainDKIMRotation(mock.Anything, db.CompleteDomainDKIMRotationParams{
		ID: domain.ID, NewActiveSelector: &newActive, OldActiveSelector: &active, OldActiveVerified: true, PublishedAt: published,
	}).Return(db.Domain{ID: domain.ID, DkimRotatedAt: time.Now()}, nil).Once()
	queries.EXPECT().CreateAuditLog(mock.Anything, mock.MatchedBy(func(arg db.CreateAuditLogParams) bool {
		return arg.Action == "domain.dkim.rotate"
	})).Return(db.AuditLog{}, nil).Once()
	require.NoError(t, driver.completeDKIMRotation(t.Context(), domain, dnsVerificationResult{DKIMActiveVerified: true, DKIMStagingVerified: true}))
}

func TestDKIMRotationCompletionYieldsToAConcurrentChange(t *testing.T) {
	active := dkimSelector1
	domain := db.Domain{ID: uuid.New(), DkimActiveSelector: &active, DkimRotationPublishedAt: pgtype.Timestamptz{Time: time.Now(), Valid: true}}
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().CompleteDomainDKIMRotation(mock.Anything, mock.Anything).Return(db.Domain{}, pgx.ErrNoRows).Once()

	err := (&dnsVerificationDriver{queries: queries}).completeDKIMRotation(t.Context(), domain, dnsVerificationResult{DKIMStagingVerified: true})

	require.NoError(t, err, "a rotation another verification completed is not an error, and records no audit")
}

func TestDKIMRotationPropagationKeepsTheDomainVerifiedForABoundedTime(t *testing.T) {
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) db.Domain {
		return db.Domain{DkimRotationPublishedAt: pgtype.Timestamptz{Time: now.Add(-ago), Valid: true}}
	}

	assert.False(t, dkimRotationPropagating(db.Domain{}, now), "no rotation in progress")
	assert.True(t, dkimRotationPropagating(at(47*time.Hour), now))
	assert.False(t, dkimRotationPropagating(at(48*time.Hour), now), "a standby that never verifies suspends the domain")
}

func TestDKIMRotationIntervalHasADefaultAndAFloor(t *testing.T) {
	assert.Equal(t, 180*24*time.Hour, dkimRotationInterval(0))
	assert.Equal(t, 7*24*time.Hour, dkimRotationInterval(time.Hour), "never inside the cool-down")
	assert.Equal(t, 30*24*time.Hour, dkimRotationInterval(30*24*time.Hour))
}

func TestStandbyAndActiveSelectorsFollowTheDomain(t *testing.T) {
	s2 := dkimSelector2
	assert.Equal(t, dkimSelector1, activeDKIMSelector(db.Domain{}))
	assert.Equal(t, dkimSelector2, activeDKIMSelector(db.Domain{DkimActiveSelector: &s2}))
	assert.Equal(t, dkimSelector2, standbyDKIMSelector(dkimSelector1))
	assert.Equal(t, dkimSelector1, standbyDKIMSelector(dkimSelector2))
}
