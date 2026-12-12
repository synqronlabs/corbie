package ippool

import (
	"context"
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
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
)

func newJournal(t *testing.T, store Store, streams Streams, configs, suppressions Bucket, schedules WarmupSchedules) *Journal {
	t.Helper()
	journal, err := NewJournal(JournalOptions{
		Store: store, Streams: streams, Configs: configs, Suppressions: suppressions,
		Schedules: schedules, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return journal
}

func TestConvergePoolsEnsuresEveryStreamAndActivatesReadyPools(t *testing.T) {
	ready := db.IpPool{ID: uuid.New(), Name: "ready", StreamType: streamTypeTransactional, Status: poolStatusProvisioning, Weight: 42}
	live := db.IpPool{ID: uuid.New(), Name: "live", StreamType: streamTypeMarketing, Status: poolStatusActive, Weight: 100}
	store := &fakeStore{pools: []db.IpPool{ready, live}, pool: ready}
	streams := &fakeStreams{}
	journal := newJournal(t, store, streams, &fakeBucket{}, &fakeBucket{}, nil)

	summary, err := journal.ConvergePools(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, summary.Pools)
	assert.Equal(t, 1, summary.Activated)
	assert.Equal(t, 0, summary.Waiting)
	assert.ElementsMatch(t, []uuid.UUID{ready.ID, live.ID}, streams.poolIDs)
	require.NotNil(t, store.reconcile)
	assert.Equal(t, poolStatusActive, store.reconcile.Status)
	assert.Equal(t, int32(42), store.reconcile.Weight)
}

func TestConvergePoolsPrunesStreamsWithNoPool(t *testing.T) {
	pool := db.IpPool{ID: uuid.New(), Name: "live", Status: poolStatusActive}
	orphan := uuid.New()
	store := &fakeStore{pools: []db.IpPool{pool}}
	streams := &fakeStreams{existing: []uuid.UUID{pool.ID, orphan}}
	journal := newJournal(t, store, streams, &fakeBucket{}, &fakeBucket{}, nil)

	summary, err := journal.ConvergePools(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Pruned)
	assert.Equal(t, []uuid.UUID{orphan}, streams.deleted)
}

func TestConvergeAgentsPublishesActiveConfigurationsAndRemovesStaleOnes(t *testing.T) {
	active := db.EdgeAgent{ID: uuid.New(), Name: "edge-a", Status: agentStatusActive, ConfigGeneration: 3}
	stale := uuid.New()
	configs := &fakeBucket{values: map[string][]byte{bus.AgentConfigKey(stale): []byte("stale")}}
	journal := newJournal(t, &fakeStore{activeAgents: []db.EdgeAgent{active}}, &fakeStreams{}, configs, &fakeBucket{}, nil)

	count, err := journal.ConvergeAgents(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, count)
	assert.Contains(t, configs.values, bus.AgentConfigKey(active.ID))
	assert.Equal(t, []string{bus.AgentConfigKey(stale)}, configs.deleted)
}

func TestConvergeSuppressionsWritesBothListsAndRemovesStaleEntries(t *testing.T) {
	tenantID := uuid.New()
	globalReason, tenantReason := "hard bounce", "unsubscribe"
	store := &fakeStore{
		globalSuppressions: []db.ListAllGlobalSuppressionsRow{
			{CanonicalEmailAddress: "global@example.test", Reason: &globalReason, FeedbackCount: 2},
		},
		tenantSuppressions: []db.ListAllTenantSuppressionsRow{
			{TenantID: tenantID, CanonicalEmailAddress: "tenant@example.test", Reason: &tenantReason, FeedbackCount: 5},
		},
	}
	suppressions := &fakeBucket{}
	journal := newJournal(t, store, &fakeStreams{}, &fakeBucket{}, suppressions, nil)

	count, err := journal.ConvergeSuppressions(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, count)
	globalKey := bus.GlobalSuppressionKey(bus.SuppressionRecipientHash("global@example.test"))
	tenantKey := bus.TenantSuppressionKey(tenantID, bus.SuppressionRecipientHash("tenant@example.test"))
	require.Contains(t, suppressions.values, globalKey)
	require.Contains(t, suppressions.values, tenantKey)

	var value events.SuppressedRecipient
	require.NoError(t, proto.Unmarshal(suppressions.values[tenantKey], &value))
	assert.Equal(t, "unsubscribe", value.GetReason())
	assert.Equal(t, uint64(5), value.GetFeedbackCount())

	var globalValue events.SuppressedRecipient
	require.NoError(t, proto.Unmarshal(suppressions.values[globalKey], &globalValue))
	assert.Equal(t, uint64(2), globalValue.GetFeedbackCount())
}

func TestConvergeSuppressionsRemovesAnEntryPostgresNoLongerHas(t *testing.T) {
	suppressions := &fakeBucket{values: map[string][]byte{"suppress.g.stale": []byte("stale")}}
	journal := newJournal(t, &fakeStore{}, &fakeStreams{}, &fakeBucket{}, suppressions, nil)

	_, err := journal.ConvergeSuppressions(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"suppress.g.stale"}, suppressions.deleted)
}

func TestConvergePoolsLeavesAnEmptyPoolWaiting(t *testing.T) {
	pool := db.IpPool{ID: uuid.New(), Name: "empty", StreamType: streamTypeTransactional, Status: poolStatusProvisioning}
	store := &fakeStore{pools: []db.IpPool{pool}, reconcileErr: pgx.ErrNoRows}
	journal := newJournal(t, store, &fakeStreams{}, &fakeBucket{}, &fakeBucket{}, nil)

	summary, err := journal.ConvergePools(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, summary.Pools)
	assert.Equal(t, 0, summary.Activated)
	assert.Equal(t, 1, summary.Waiting)
}

func TestConvergePoolsReportsAFailedPoolAndContinues(t *testing.T) {
	store := &fakeStore{pools: []db.IpPool{
		{ID: uuid.New(), Status: poolStatusActive},
		{ID: uuid.New(), Status: poolStatusActive},
	}}
	streams := &fakeStreams{err: errors.New("no share left")}
	journal := newJournal(t, store, streams, &fakeBucket{}, &fakeBucket{}, nil)

	summary, err := journal.ConvergePools(context.Background())
	require.ErrorContains(t, err, "converge pool")
	assert.Equal(t, 2, summary.Pools, "the pass continues past a pool it cannot converge")
	assert.Equal(t, 2, summary.Failed)
	assert.Len(t, streams.poolIDs, 2)
}

func TestConvergePoolReportsAnUnknownPool(t *testing.T) {
	journal := newJournal(t, &fakeStore{poolErr: pgx.ErrNoRows}, &fakeStreams{}, &fakeBucket{}, &fakeBucket{}, nil)
	require.ErrorIs(t, journal.ConvergePool(context.Background(), uuid.New()), ErrPoolNotFound)
}

func TestPublishAgentConfigWritesAddressesWarmupAndGeneration(t *testing.T) {
	agentID, poolID, scheduleID := uuid.New(), uuid.New(), uuid.New()
	startedAt := time.Date(2026, time.January, 2, 3, 4, 5, 0, time.UTC)
	address := db.IpAddress{
		ID: uuid.New(), IpAddress: netip.MustParseAddr("203.0.113.30"), Status: addressStatusActive,
		PoolID: &poolID, WarmupScheduleID: &scheduleID,
		WarmupStartedAt: pgtype.Timestamptz{Time: startedAt, Valid: true},
		SentToday:       12, SentTodayDate: pgtype.Date{Time: startedAt, Valid: true},
	}
	configs := &fakeBucket{}
	schedules := &fakeSchedules{schedules: map[uuid.UUID]db.WarmupSchedule{
		scheduleID: {ID: scheduleID, Name: "standard", Steps: []byte(`[{"day":1,"daily_cap":50},{"day":2,"daily_cap":100}]`)},
	}}
	journal := newJournal(t, &fakeStore{agentAddresses: []db.IpAddress{address}}, &fakeStreams{}, configs, &fakeBucket{}, schedules)

	require.NoError(t, journal.PublishAgentConfig(context.Background(), agentID, 7))
	payload, ok := configs.values[bus.AgentConfigKey(agentID)]
	require.True(t, ok)

	var config events.EdgeAgentConfig
	require.NoError(t, proto.Unmarshal(payload, &config))
	assert.Equal(t, agentID.String(), config.GetAgentId())
	assert.Equal(t, uint64(7), config.GetGeneration())
	require.Len(t, config.GetIps(), 1)
	ip := config.GetIps()[0]
	assert.Equal(t, "203.0.113.30", ip.GetPublicIp())
	assert.Equal(t, poolID.String(), ip.GetPoolId())
	assert.Equal(t, events.AgentIPStatus_AGENT_IP_STATUS_ACTIVE, ip.GetStatus())
	assert.Equal(t, startedAt.UnixMilli(), ip.GetWarmupStartedAtUnixMs())
	assert.Equal(t, uint64(12), ip.GetSentToday())
	assert.Equal(t, "2026-01-02", ip.GetSentTodayDate())
	require.NotNil(t, ip.GetWarmup())
	assert.Equal(t, "standard", ip.GetWarmup().GetName())
	require.Len(t, ip.GetWarmup().GetSteps(), 2)
	assert.Equal(t, uint64(100), ip.GetWarmup().GetSteps()[1].GetDailyCap())
}

func TestPublishAgentConfigGivesARelayPoolsAddressesNoWarmup(t *testing.T) {
	agentID, poolID, scheduleID := uuid.New(), uuid.New(), uuid.New()
	address := db.IpAddress{
		ID: uuid.New(), IpAddress: netip.MustParseAddr("203.0.113.32"), Status: addressStatusActive,
		PoolID: &poolID, WarmupScheduleID: &scheduleID,
		WarmupStartedAt: pgtype.Timestamptz{Time: time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC), Valid: true},
	}
	configs := &fakeBucket{}
	store := &fakeStore{agentAddresses: []db.IpAddress{address}, pool: db.IpPool{ID: poolID, StreamType: streamTypeRelay}}
	journal := newJournal(t, store, &fakeStreams{}, configs, &fakeBucket{}, nil)

	require.NoError(t, journal.PublishAgentConfig(context.Background(), agentID, 1), "the schedule is not even read")
	var config events.EdgeAgentConfig
	require.NoError(t, proto.Unmarshal(configs.values[bus.AgentConfigKey(agentID)], &config))
	require.Len(t, config.GetIps(), 1)
	assert.Nil(t, config.GetIps()[0].GetWarmup(), "the agent treats the address as warm")
}

func TestPublishAgentConfigRefusesToTreatAWarmingAddressAsWarm(t *testing.T) {
	address := db.IpAddress{
		ID: uuid.New(), IpAddress: netip.MustParseAddr("203.0.113.31"), Status: addressStatusProvisioning,
		WarmupScheduleID: ptr(uuid.New()),
	}
	journal := newJournal(t, &fakeStore{agentAddresses: []db.IpAddress{address}}, &fakeStreams{}, &fakeBucket{}, &fakeBucket{}, nil)
	err := journal.PublishAgentConfig(context.Background(), uuid.New(), 1)
	require.ErrorIs(t, err, ErrWarmupScheduleUnavailable)
}

func TestRemoveAgentConfigDeletesTheEntry(t *testing.T) {
	agentID := uuid.New()
	configs := &fakeBucket{}
	journal := newJournal(t, &fakeStore{}, &fakeStreams{}, configs, &fakeBucket{}, nil)
	require.NoError(t, journal.RemoveAgentConfig(context.Background(), agentID))
	assert.Equal(t, []string{bus.AgentConfigKey(agentID)}, configs.deleted)
}

func TestSuppressionProjectionUsesTheGlobalAndWorkspaceKeys(t *testing.T) {
	global, tenant := &fakeBucket{}, &fakeBucket{}
	journal := newJournal(t, &fakeStore{}, &fakeStreams{}, &fakeBucket{}, global, nil)
	at := time.Date(2026, time.March, 4, 5, 6, 7, 0, time.UTC)
	recipient := "user@example.test"

	require.NoError(t, journal.PublishSuppression(context.Background(), nil, recipient, "hard bounce", 3, at))
	globalKey := bus.GlobalSuppressionKey(bus.SuppressionRecipientHash(recipient))
	require.Contains(t, global.values, globalKey)
	var globalValue events.SuppressedRecipient
	require.NoError(t, proto.Unmarshal(global.values[globalKey], &globalValue))
	assert.Equal(t, "hard bounce", globalValue.GetReason())
	assert.Equal(t, uint64(3), globalValue.GetFeedbackCount())
	assert.Equal(t, at.UnixMilli(), globalValue.GetSuppressedAtUnixMs())

	tenantID := uuid.New()
	journal = newJournal(t, &fakeStore{}, &fakeStreams{}, &fakeBucket{}, tenant, nil)
	require.NoError(t, journal.PublishSuppression(context.Background(), &tenantID, recipient, "complaint", 1, at))
	tenantKey := bus.TenantSuppressionKey(tenantID, bus.SuppressionRecipientHash(recipient))
	require.Contains(t, tenant.values, tenantKey)
	var tenantValue events.SuppressedRecipient
	require.NoError(t, proto.Unmarshal(tenant.values[tenantKey], &tenantValue))
	assert.Equal(t, uint64(1), tenantValue.GetFeedbackCount())

	require.NoError(t, journal.RemoveSuppression(context.Background(), &tenantID, recipient))
	assert.Equal(t, []string{tenantKey}, tenant.deleted)
}

func TestPublishAgentConfigRejectsUnorderedWarmupSteps(t *testing.T) {
	scheduleID := uuid.New()
	address := db.IpAddress{
		ID: uuid.New(), IpAddress: netip.MustParseAddr("203.0.113.32"), Status: addressStatusActive,
		WarmupScheduleID: &scheduleID,
	}
	schedules := &fakeSchedules{schedules: map[uuid.UUID]db.WarmupSchedule{
		scheduleID: {ID: scheduleID, Name: "broken", Steps: []byte(`[{"day":2,"daily_cap":100},{"day":1,"daily_cap":50}]`)},
	}}
	journal := newJournal(t, &fakeStore{agentAddresses: []db.IpAddress{address}}, &fakeStreams{}, &fakeBucket{}, &fakeBucket{}, schedules)
	err := journal.PublishAgentConfig(context.Background(), uuid.New(), 1)
	assert.ErrorContains(t, err, "ascending")
}
