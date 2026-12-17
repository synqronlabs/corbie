// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

// fakeAgents answers the edge-agent lifecycle. The embedded Querier is nil, so an unexpected call
// panics.
type fakeAgents struct {
	db.Querier

	agent    db.EdgeAgent
	agentErr error

	tokenAgent db.EdgeAgent
	tokenErr   error

	createdAgent  db.EdgeAgent
	createdName   string
	createdHash   []byte
	createdExpiry time.Time
	createErr     error

	activated   db.EdgeAgent
	activateErr error

	rotated   db.EdgeAgent
	rotateErr error

	revoked   db.EdgeAgent
	revokeErr error

	reportedAgent  db.EdgeAgent
	reportAgentErr error

	bumped  db.EdgeAgent
	bumpErr error

	poolIDs  [][]uuid.UUID
	poolCall int

	addresses       []db.IpAddress
	existingAddress db.IpAddress
	existingErr     error
	reportedAddress db.IpAddress
	reportedIPs     []db.ReportIPAddressParams
	reportIPErr     error
	statusUpdates   []db.UpdateIPAddressStatusParams
	statusUpdateErr error
}

func (f *fakeAgents) GetEdgeAgent(context.Context, uuid.UUID) (db.EdgeAgent, error) {
	return f.agent, f.agentErr
}

func (f *fakeAgents) GetEdgeAgentByEnrollmentTokenHash(context.Context, []byte) (db.EdgeAgent, error) {
	return f.tokenAgent, f.tokenErr
}

func (f *fakeAgents) CreateEnrollingAgent(_ context.Context, arg db.CreateEnrollingAgentParams) (db.EdgeAgent, error) {
	f.createdName = arg.Name
	f.createdHash = arg.EnrollmentTokenHash
	f.createdExpiry = arg.EnrollmentExpiresAt.Time
	return f.createdAgent, f.createErr
}

func (f *fakeAgents) ActivateEdgeAgent(context.Context, db.ActivateEdgeAgentParams) (db.EdgeAgent, error) {
	return f.activated, f.activateErr
}

func (f *fakeAgents) SetEdgeAgentCredential(context.Context, db.SetEdgeAgentCredentialParams) (db.EdgeAgent, error) {
	return f.rotated, f.rotateErr
}

func (f *fakeAgents) RevokeEdgeAgent(context.Context, uuid.UUID) (db.EdgeAgent, error) {
	return f.revoked, f.revokeErr
}

func (f *fakeAgents) RecordEdgeAgentReport(context.Context, db.RecordEdgeAgentReportParams) (db.EdgeAgent, error) {
	return f.reportedAgent, f.reportAgentErr
}

func (f *fakeAgents) BumpEdgeAgentGeneration(context.Context, uuid.UUID) (db.EdgeAgent, error) {
	return f.bumped, f.bumpErr
}

func (f *fakeAgents) ListEdgeAgentPoolIDs(context.Context, *uuid.UUID) ([]uuid.UUID, error) {
	if len(f.poolIDs) == 0 {
		return nil, nil
	}
	index := min(f.poolCall, len(f.poolIDs)-1)
	f.poolCall++
	return f.poolIDs[index], nil
}

func (f *fakeAgents) ListIPAddressesByAgent(context.Context, *uuid.UUID) ([]db.IpAddress, error) {
	return f.addresses, nil
}

func (f *fakeAgents) GetIPAddressByAddress(context.Context, netip.Addr) (db.IpAddress, error) {
	return f.existingAddress, f.existingErr
}

func (f *fakeAgents) ReportIPAddress(_ context.Context, arg db.ReportIPAddressParams) (db.IpAddress, error) {
	f.reportedIPs = append(f.reportedIPs, arg)
	if f.reportIPErr != nil {
		return db.IpAddress{}, f.reportIPErr
	}
	return f.reportedAddress, nil
}

func (f *fakeAgents) UpdateIPAddressStatus(_ context.Context, arg db.UpdateIPAddressStatusParams) (db.IpAddress, error) {
	f.statusUpdates = append(f.statusUpdates, arg)
	return db.IpAddress{}, f.statusUpdateErr
}

// fakePublisher records the agent configuration entries a Journal would write.
type fakePublisher struct {
	published map[uuid.UUID]int64
	removed   []uuid.UUID
	err       error
}

func (p *fakePublisher) PublishAgentConfig(_ context.Context, agentID uuid.UUID, generation int64) error {
	if p.err != nil {
		return p.err
	}
	if p.published == nil {
		p.published = map[uuid.UUID]int64{}
	}
	p.published[agentID] = generation
	return nil
}

func (p *fakePublisher) RemoveAgentConfig(_ context.Context, agentID uuid.UUID) error {
	p.removed = append(p.removed, agentID)
	return p.err
}

type fakeCredentials struct {
	seed   string
	public string
	err    error
}

func (c fakeCredentials) Generate() (string, string, error) { return c.seed, c.public, c.err }

func newAgentService(t *testing.T, store AgentStore, configs ConfigPublisher, credentials CredentialGenerator) *AgentService {
	t.Helper()
	svc, err := NewAgentService(AgentOptions{
		Store: store, Configs: configs, Credentials: credentials,
		Logger: slog.New(slog.DiscardHandler), Clock: func() time.Time { return time.Date(2026, time.June, 1, 0, 0, 0, 0, time.UTC) },
	})
	require.NoError(t, err)
	return svc
}

func TestEnrollExchangesASingleUseToken(t *testing.T) {
	agentID := uuid.New()
	store := &fakeAgents{
		tokenAgent: db.EdgeAgent{
			ID: agentID, Status: agentStatusEnrolling,
			EnrollmentExpiresAt: pgtype.Timestamptz{Time: time.Date(2026, time.June, 2, 0, 0, 0, 0, time.UTC), Valid: true},
		},
		activated: db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
	}
	publisher := &fakePublisher{}
	svc := newAgentService(t, store, publisher, fakeCredentials{seed: "SEED", public: "UABC"})

	credential, err := svc.Enroll(context.Background(), "token")
	require.NoError(t, err)
	assert.Equal(t, agentID, credential.AgentID)
	assert.Equal(t, "SEED", credential.Seed)
	assert.Equal(t, int64(1), publisher.published[agentID])
}

func TestEnrollRefusesUnknownExpiredAndUsedTokens(t *testing.T) {
	svc := newAgentService(t, &fakeAgents{tokenErr: pgx.ErrNoRows}, &fakePublisher{}, fakeCredentials{seed: "SEED", public: "UABC"})
	_, err := svc.Enroll(context.Background(), "token")
	require.ErrorIs(t, err, ErrEnrollmentInvalid)

	expired := &fakeAgents{tokenAgent: db.EdgeAgent{
		Status:              agentStatusEnrolling,
		EnrollmentExpiresAt: pgtype.Timestamptz{Time: time.Date(2026, time.May, 1, 0, 0, 0, 0, time.UTC), Valid: true},
	}}
	svc = newAgentService(t, expired, &fakePublisher{}, fakeCredentials{seed: "SEED", public: "UABC"})
	_, err = svc.Enroll(context.Background(), "token")
	require.ErrorIs(t, err, ErrEnrollmentInvalid)

	used := &fakeAgents{tokenAgent: db.EdgeAgent{Status: agentStatusActive}}
	svc = newAgentService(t, used, &fakePublisher{}, fakeCredentials{seed: "SEED", public: "UABC"})
	_, err = svc.Enroll(context.Background(), "token")
	require.ErrorIs(t, err, ErrEnrollmentInvalid)
}

func TestRotateRequiresAnActiveAgent(t *testing.T) {
	agentID := uuid.New()
	store := &fakeAgents{
		agent:   db.EdgeAgent{ID: agentID, Status: agentStatusActive},
		rotated: db.EdgeAgent{ID: agentID, Status: agentStatusActive},
	}
	svc := newAgentService(t, store, &fakePublisher{}, fakeCredentials{seed: "NEW", public: "UNEW"})
	credential, err := svc.Rotate(context.Background(), agentID)
	require.NoError(t, err)
	assert.Equal(t, "NEW", credential.Seed)

	store.agent.Status = agentStatusRevoked
	_, err = svc.Rotate(context.Background(), agentID)
	require.ErrorIs(t, err, ErrAgentStateConflict)
}

func TestRevokeRemovesTheConfigurationAndIsIdempotent(t *testing.T) {
	agentID := uuid.New()
	publisher := &fakePublisher{}
	store := &fakeAgents{
		agent:   db.EdgeAgent{ID: agentID, Status: agentStatusActive},
		revoked: db.EdgeAgent{ID: agentID, Status: agentStatusRevoked},
	}
	svc := newAgentService(t, store, publisher, fakeCredentials{})
	require.NoError(t, svc.Revoke(context.Background(), agentID))
	assert.Equal(t, []uuid.UUID{agentID}, publisher.removed)

	store.agent.Status = agentStatusRevoked
	require.NoError(t, svc.Revoke(context.Background(), agentID))
	assert.Len(t, publisher.removed, 1, "revoking a revoked agent changes nothing")
}

func TestStatusMapsAnUnknownAgent(t *testing.T) {
	svc := newAgentService(t, &fakeAgents{agentErr: pgx.ErrNoRows}, &fakePublisher{}, fakeCredentials{})
	_, err := svc.Status(context.Background(), uuid.New())
	require.ErrorIs(t, err, ErrAgentNotFound)
}

func TestReportBumpsTheGenerationWhenThePoolsChange(t *testing.T) {
	agentID, poolA, poolB := uuid.New(), uuid.New(), uuid.New()
	store := &fakeAgents{
		agent:         db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 3},
		reportedAgent: db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 3},
		bumped:        db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 4},
		poolIDs:       [][]uuid.UUID{{poolA}, {poolA, poolB}},
		addresses:     []db.IpAddress{},
	}
	publisher := &fakePublisher{}
	svc := newAgentService(t, store, publisher, fakeCredentials{})

	require.NoError(t, svc.Report(context.Background(), Report{AgentID: agentID, Version: "1.2.3"}))
	assert.Equal(t, int64(4), publisher.published[agentID], "a changed pool set reconnects the agent")
}

func TestReportPausesAnAddressWhoseRecheckFailed(t *testing.T) {
	agentID := uuid.New()
	addressID := uuid.New()
	store := &fakeAgents{
		agent:           db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		reportedAgent:   db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		existingAddress: db.IpAddress{ID: addressID, AgentID: &agentID, Status: addressStatusActive},
		poolIDs:         [][]uuid.UUID{{}},
	}
	svc := newAgentService(t, store, &fakePublisher{}, fakeCredentials{})

	err := svc.Report(context.Background(), Report{
		AgentID: agentID,
		Addresses: []ReportedIP{{
			PublicIP: "203.0.113.40", PTRHostname: "mail.example.test", FCRDNSOK: false,
		}},
	})
	require.NoError(t, err)
	require.Len(t, store.statusUpdates, 1)
	assert.Equal(t, addressID, store.statusUpdates[0].ID, "the address is paused before the failed check is recorded")
	assert.Equal(t, addressStatusPaused, store.statusUpdates[0].Status)
	require.NotNil(t, store.statusUpdates[0].PauseReason)
	assert.Equal(t, fcrDNSRecheckPauseReason, *store.statusUpdates[0].PauseReason)
	require.Len(t, store.reportedIPs, 1)
	assert.False(t, store.reportedIPs[0].FcrdnsCheckedAt.Valid, "a failed check records no completed check")
}

// An active address must keep a PTR and a check time, so when it cannot be paused (for example the
// pool's last active address) the failed check is not recorded over them and the report succeeds.
func TestReportKeepsTheCheckOfAnAddressThatCouldNotBePaused(t *testing.T) {
	agentID := uuid.New()
	ptr := "mail.example.test"
	checked := pgtype.Timestamptz{Time: time.Unix(1_800_000_000, 0).UTC(), Valid: true}
	store := &fakeAgents{
		agent:         db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		reportedAgent: db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		existingAddress: db.IpAddress{
			ID: uuid.New(), AgentID: &agentID, Status: addressStatusActive, PtrHostname: &ptr, FcrdnsCheckedAt: checked,
		},
		statusUpdateErr: errors.New("pool would lose its last active address"),
		poolIDs:         [][]uuid.UUID{{}},
	}
	svc := newAgentService(t, store, &fakePublisher{}, fakeCredentials{})

	err := svc.Report(context.Background(), Report{
		AgentID:   agentID,
		Addresses: []ReportedIP{{PublicIP: "203.0.113.40", FCRDNSOK: false}},
	})
	require.NoError(t, err)
	require.Len(t, store.statusUpdates, 1)
	require.Len(t, store.reportedIPs, 1)
	require.NotNil(t, store.reportedIPs[0].PtrHostname)
	assert.Equal(t, ptr, *store.reportedIPs[0].PtrHostname)
	assert.Equal(t, checked, store.reportedIPs[0].FcrdnsCheckedAt)
}

// A resolver failure on the agent says nothing about the address's PTR: the address keeps its
// recorded check and status, where a failed check would pause it.
func TestReportKeepsAnAddressWhoseRecheckWasIndeterminate(t *testing.T) {
	agentID := uuid.New()
	ptr := "mail.example.test"
	checked := pgtype.Timestamptz{Time: time.Unix(1_800_000_000, 0).UTC(), Valid: true}
	store := &fakeAgents{
		agent:         db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		reportedAgent: db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		existingAddress: db.IpAddress{
			ID: uuid.New(), AgentID: &agentID, Status: addressStatusActive, PtrHostname: &ptr, FcrdnsCheckedAt: checked,
		},
		reportedAddress: db.IpAddress{ID: uuid.New(), Status: addressStatusActive},
		poolIDs:         [][]uuid.UUID{{}},
	}
	svc := newAgentService(t, store, &fakePublisher{}, fakeCredentials{})

	err := svc.Report(context.Background(), Report{
		AgentID:   agentID,
		Addresses: []ReportedIP{{PublicIP: "203.0.113.40", FCRDNSOK: false, FCRDNSIndeterminate: true}},
	})
	require.NoError(t, err)
	require.Len(t, store.reportedIPs, 1)
	require.NotNil(t, store.reportedIPs[0].PtrHostname)
	assert.Equal(t, ptr, *store.reportedIPs[0].PtrHostname, "the recorded PTR is kept")
	assert.Equal(t, checked, store.reportedIPs[0].FcrdnsCheckedAt, "the recorded check is kept")
	assert.Empty(t, store.statusUpdates, "an indeterminate recheck does not pause the address")
}

// An address first reported with an indeterminate check records no check, whatever the agent
// carried from before.
func TestReportRecordsNoCheckForANewAddressWithAnIndeterminateCheck(t *testing.T) {
	agentID := uuid.New()
	store := &fakeAgents{
		agent:           db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		reportedAgent:   db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		existingErr:     pgx.ErrNoRows,
		reportedAddress: db.IpAddress{ID: uuid.New(), Status: addressStatusProvisioning},
		poolIDs:         [][]uuid.UUID{{}},
	}
	svc := newAgentService(t, store, &fakePublisher{}, fakeCredentials{})

	err := svc.Report(context.Background(), Report{
		AgentID: agentID,
		Addresses: []ReportedIP{{
			PublicIP: "203.0.113.41", PTRHostname: "mail.example.test", FCRDNSOK: true,
			FCRDNSCheckedAt: time.Unix(1_800_000_000, 0), FCRDNSIndeterminate: true,
		}},
	})
	require.NoError(t, err)
	require.Len(t, store.reportedIPs, 1)
	assert.Nil(t, store.reportedIPs[0].PtrHostname)
	assert.False(t, store.reportedIPs[0].FcrdnsCheckedAt.Valid)
	assert.Empty(t, store.statusUpdates)
}

func TestReportFromProtoCarriesAnIndeterminateCheck(t *testing.T) {
	agentID := uuid.New()
	report := reportFromProto(agentID, &events.EdgeAgentReport{Ips: []*events.ReportedIP{
		{PublicIp: "203.0.113.40", FcrdnsIndeterminate: true},
		{PublicIp: "203.0.113.41"},
	}})
	require.Len(t, report.Addresses, 2)
	assert.True(t, report.Addresses[0].FCRDNSIndeterminate)
	assert.False(t, report.Addresses[1].FCRDNSIndeterminate, "an agent that predates the field reports definitive checks")
}

func TestReportRequiresAnActiveAgent(t *testing.T) {
	svc := newAgentService(t, &fakeAgents{agent: db.EdgeAgent{Status: agentStatusEnrolling}}, &fakePublisher{}, fakeCredentials{})
	err := svc.Report(context.Background(), Report{AgentID: uuid.New()})
	require.ErrorIs(t, err, ErrAgentStateConflict)
}

func TestReportRecordsTheVersionAndLastSeen(t *testing.T) {
	agentID := uuid.New()
	store := &fakeAgents{
		agent:         db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 2},
		reportedAgent: db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 2},
		poolIDs:       [][]uuid.UUID{{}, {}},
	}
	svc := newAgentService(t, store, &fakePublisher{}, fakeCredentials{})
	require.NoError(t, svc.Report(context.Background(), Report{AgentID: agentID, Version: "9.9.9"}))
	assert.Equal(t, 2, store.poolCall, "the pool set is compared before and after the report")
	assert.Empty(t, store.statusUpdates)
}

func TestIssueEnrollmentStoresOnlyTheTokenHash(t *testing.T) {
	agentID := uuid.New()
	store := &fakeAgents{createdAgent: db.EdgeAgent{ID: agentID, Status: agentStatusEnrolling}}
	svc := newAgentService(t, store, &fakePublisher{}, fakeCredentials{})

	enrollment, err := svc.IssueEnrollment(context.Background(), "edge-1")
	require.NoError(t, err)
	assert.Equal(t, agentID, enrollment.AgentID)
	assert.NotEmpty(t, enrollment.Token)
	assert.Equal(t, "edge-1", store.createdName)
	hash := sha256.Sum256([]byte(enrollment.Token))
	assert.Equal(t, hash[:], store.createdHash, "only the token's hash is stored")
	assert.Equal(t, enrollment.ExpiresAt, store.createdExpiry)
}

func TestIssueEnrollmentValidatesTheName(t *testing.T) {
	svc := newAgentService(t, &fakeAgents{}, &fakePublisher{}, fakeCredentials{})
	for _, name := range []string{"", "Edge-1", "edge_1", "edge 1"} {
		_, err := svc.IssueEnrollment(context.Background(), name)
		var invalid *api.ValidationError
		require.ErrorAs(t, err, &invalid, name)
	}
}

func TestIssueEnrollmentMapsADuplicateName(t *testing.T) {
	svc := newAgentService(t, &fakeAgents{createErr: uniqueViolation(constraintAgentName)}, &fakePublisher{}, fakeCredentials{})
	_, err := svc.IssueEnrollment(context.Background(), "edge-1")
	require.ErrorIs(t, err, ErrAgentNameTaken)
}

func TestReportRefusesAnAddressAnotherAgentHolds(t *testing.T) {
	agentID := uuid.New()
	store := &fakeAgents{
		agent:           db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		reportedAgent:   db.EdgeAgent{ID: agentID, Status: agentStatusActive, ConfigGeneration: 1},
		existingAddress: db.IpAddress{AgentID: ptr(uuid.New())},
		poolIDs:         [][]uuid.UUID{{}},
	}
	svc := newAgentService(t, store, &fakePublisher{}, fakeCredentials{})

	err := svc.Report(context.Background(), Report{
		AgentID:   agentID,
		Addresses: []ReportedIP{{PublicIP: "203.0.113.41", FCRDNSOK: true}},
	})
	require.ErrorIs(t, err, ErrAddressClaimed)
	assert.Empty(t, store.reportedIPs, "the report never reaches the address")
}
