package ippool

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// convergencePageSize is how many pools one page of the control plane's convergence reads.
const convergencePageSize = 100

// Streams converges a pool's stream and durable consumer, and removes streams whose pool is gone.
// *bus.Client implements it.
type Streams interface {
	EnsurePoolStream(ctx context.Context, poolID uuid.UUID) error
	DeletePoolStream(ctx context.Context, poolID uuid.UUID) error
	PoolStreamIDs(ctx context.Context) ([]uuid.UUID, error)
}

// Bucket is a key-value bucket edge agents watch. jetstream.KeyValue implements it.
type Bucket interface {
	Put(ctx context.Context, key string, value []byte) (uint64, error)
	Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error
	ListKeys(ctx context.Context, opts ...jetstream.WatchOpt) (jetstream.KeyLister, error)
}

// WarmupSchedules reads an address's named warmup schedule. The baseline has no query for
// warmup_schedules yet, so a Journal may be built without one; publishing an address that has a
// schedule then fails rather than treating a warming address as warm.
type WarmupSchedules interface {
	GetWarmupSchedule(ctx context.Context, id uuid.UUID) (db.WarmupSchedule, error)
}

// JournalOptions are what a Journal is built from. Store, Streams, the two buckets, and Logger are
// required; Schedules is needed only once an address carries a warmup schedule.
type JournalOptions struct {
	Store        Store
	Streams      Streams
	Configs      Bucket
	Suppressions Bucket
	Schedules    WarmupSchedules
	Logger       *slog.Logger
}

// Journal converges the state edge agents read: each pool's stream, each agent's configuration,
// and the suppression projection. Postgres stays authoritative and the control plane's background
// pass calls it.
//
// It does not write EDGE_HOLDS: tenant owns that entry, and service/scheduler's hold reconciliation
// republishes it from Postgres when a live publish was missed.
type Journal struct {
	store        Store
	streams      Streams
	configs      Bucket
	suppressions Bucket
	schedules    WarmupSchedules
	logger       *slog.Logger
}

// NewJournal checks the dependencies and returns the Journal.
func NewJournal(opts JournalOptions) (*Journal, error) {
	if opts.Store == nil || opts.Streams == nil || opts.Configs == nil || opts.Suppressions == nil || opts.Logger == nil {
		return nil, errors.New("ippool: journal store, streams, configuration bucket, suppression bucket, and logger are required")
	}
	return &Journal{
		store: opts.Store, streams: opts.Streams, configs: opts.Configs, suppressions: opts.Suppressions,
		schedules: opts.Schedules, logger: opts.Logger,
	}, nil
}

// Convergence is what one pass of the pool reconciliation did.
type Convergence struct {
	// Pools is how many pool streams were converged.
	Pools int
	// Activated is how many provisioning pools the pass moved to active.
	Activated int
	// Waiting is how many provisioning pools still have no active address.
	Waiting int
	// Failed is how many pools the pass could not converge. The pass continues past them and
	// returns their errors together.
	Failed int
	// Pruned is how many streams belonged to no pool and were removed.
	Pruned int
}

// ConvergePools ensures every pool's stream and consumer exists and activates each provisioning
// pool that now holds an active address. A pool that cannot be converged is reported and the pass
// continues, so one bad pool does not starve the others.
func (j *Journal) ConvergePools(ctx context.Context) (Convergence, error) {
	var summary Convergence
	var failures []error
	known := make(map[uuid.UUID]struct{})
	var afterName string
	var afterID uuid.UUID
	for {
		pools, err := j.store.ListIPPools(ctx, db.ListIPPoolsParams{
			HasCursor: afterName != "", AfterName: afterName, AfterID: afterID, Limit: convergencePageSize,
		})
		if err != nil {
			return summary, fmt.Errorf("ippool: list pools to converge: %w", err)
		}
		for _, pool := range pools {
			known[pool.ID] = struct{}{}
			activated, err := j.converge(ctx, pool)
			summary.Pools++
			switch {
			case err != nil:
				summary.Failed++
				failures = append(failures, err)
				j.log(ctx).ErrorContext(ctx, "converge pool failed", "pool_id", pool.ID, "err", err)
			case activated:
				summary.Activated++
			case pool.Status == poolStatusProvisioning:
				summary.Waiting++
				j.log(ctx).DebugContext(ctx, "pool waits for an active address", "pool_id", pool.ID)
			}
		}
		if len(pools) < convergencePageSize {
			break
		}
		last := pools[len(pools)-1]
		afterName, afterID = last.Name, last.ID
	}
	pruned, err := j.prunePoolStreams(ctx, known)
	summary.Pruned = pruned
	if err != nil {
		failures = append(failures, err)
	}
	return summary, errors.Join(failures...)
}

// prunePoolStreams removes streams whose pool Postgres no longer has, so a deleted pool does not
// keep a share of the egress reserve.
func (j *Journal) prunePoolStreams(ctx context.Context, known map[uuid.UUID]struct{}) (int, error) {
	streamed, err := j.streams.PoolStreamIDs(ctx)
	if err != nil {
		return 0, fmt.Errorf("ippool: list pool streams: %w", err)
	}
	pruned := 0
	for _, id := range streamed {
		if _, ok := known[id]; ok {
			continue
		}
		if err := j.streams.DeletePoolStream(ctx, id); err != nil {
			return pruned, fmt.Errorf("ippool: prune pool %s stream: %w", id, err)
		}
		pruned++
		j.log(ctx).InfoContext(ctx, "pruned a stream with no pool", "pool_id", id)
	}
	return pruned, nil
}

// ConvergeAgents republishes every active agent's configuration and removes the entry of an agent
// that is no longer active. A report already republishes the reporting agent; this is the sweep
// that repairs a missed publish or a change no report carried.
func (j *Journal) ConvergeAgents(ctx context.Context) (int, error) {
	agents, err := j.store.ListActiveEdgeAgents(ctx)
	if err != nil {
		return 0, fmt.Errorf("ippool: list agents to converge: %w", err)
	}
	desired := make(map[string]struct{}, len(agents))
	var failures []error
	published := 0
	for _, agent := range agents {
		key := bus.AgentConfigKey(agent.ID)
		desired[key] = struct{}{}
		if err := j.PublishAgentConfig(ctx, agent.ID, agent.ConfigGeneration); err != nil {
			failures = append(failures, err)
			j.log(ctx).ErrorContext(ctx, "converge agent configuration failed", "agent_id", agent.ID, "err", err)
			continue
		}
		published++
	}
	keys, err := j.bucketKeys(ctx, j.configs)
	if err != nil {
		return published, errors.Join(append(failures, err)...)
	}
	for _, key := range keys {
		if _, ok := desired[key]; ok {
			continue
		}
		if err := j.configs.Delete(ctx, key); err != nil {
			failures = append(failures, fmt.Errorf("ippool: remove stale agent configuration %q: %w", key, err))
		}
	}
	return published, errors.Join(failures...)
}

// ConvergeSuppressions writes every suppression Postgres holds and removes bucket entries it no
// longer holds, so an agent's retry check converges after a missed publish or delete.
func (j *Journal) ConvergeSuppressions(ctx context.Context) (int, error) {
	desired := make(map[string]*events.SuppressedRecipient)
	global, err := j.store.ListAllGlobalSuppressions(ctx)
	if err != nil {
		return 0, fmt.Errorf("ippool: list global suppressions: %w", err)
	}
	for _, row := range global {
		desired[bus.GlobalSuppressionKey(bus.SuppressionRecipientHash(row.CanonicalEmailAddress))] = suppressionValue(row.Reason, row.AddedAt, row.FeedbackCount)
	}
	tenant, err := j.store.ListAllTenantSuppressions(ctx)
	if err != nil {
		return 0, fmt.Errorf("ippool: list tenant suppressions: %w", err)
	}
	for _, row := range tenant {
		desired[bus.TenantSuppressionKey(row.TenantID, bus.SuppressionRecipientHash(row.CanonicalEmailAddress))] = suppressionValue(row.Reason, row.AddedAt, row.FeedbackCount)
	}
	for key, value := range desired {
		payload, err := proto.Marshal(value)
		if err != nil {
			return 0, fmt.Errorf("ippool: encode suppression %q: %w", key, err)
		}
		if _, err := j.suppressions.Put(ctx, key, payload); err != nil {
			return 0, fmt.Errorf("ippool: project suppression %q: %w", key, err)
		}
	}
	keys, err := j.bucketKeys(ctx, j.suppressions)
	if err != nil {
		return len(desired), err
	}
	for _, key := range keys {
		if _, ok := desired[key]; ok {
			continue
		}
		if err := j.suppressions.Delete(ctx, key); err != nil {
			return len(desired), fmt.Errorf("ippool: remove stale suppression %q: %w", key, err)
		}
	}
	return len(desired), nil
}

// suppressionValue encodes one suppression's bucket value.
func suppressionValue(reason *string, addedAt pgtype.Timestamptz, feedbackCount int64) *events.SuppressedRecipient {
	value := &events.SuppressedRecipient{FeedbackCount: uint64(feedbackCount)} // #nosec G115 -- feedback_count is a non-negative DB count
	if reason != nil {
		value.Reason = *reason
	}
	if addedAt.Valid {
		value.SuppressedAtUnixMs = addedAt.Time.UnixMilli()
	}
	return value
}

// bucketKeys returns every current key of a bucket.
func (j *Journal) bucketKeys(ctx context.Context, bucket Bucket) ([]string, error) {
	lister, err := bucket.ListKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("ippool: list bucket keys: %w", err)
	}
	defer func() { _ = lister.Stop() }()
	var keys []string
	for key := range lister.Keys() {
		keys = append(keys, key)
	}
	return keys, nil
}

// ConvergePool converges one pool's stream and activates it when it is provisioning and ready.
func (j *Journal) ConvergePool(ctx context.Context, poolID uuid.UUID) error {
	pool, err := j.store.GetIPPool(ctx, poolID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrPoolNotFound
	}
	if err != nil {
		return fmt.Errorf("ippool: read pool to converge: %w", err)
	}
	_, err = j.converge(ctx, pool)
	return err
}

// converge ensures the pool's stream and, for a provisioning pool, asks the pool query to activate
// it. The query refuses activation until an active address exists, which is the waiting state.
func (j *Journal) converge(ctx context.Context, pool db.IpPool) (bool, error) {
	if err := j.streams.EnsurePoolStream(ctx, pool.ID); err != nil {
		return false, fmt.Errorf("ippool: converge pool %s stream: %w", pool.ID, err)
	}
	if pool.Status != poolStatusProvisioning {
		return false, nil
	}
	_, err := j.store.ReconcileIPPool(ctx, db.ReconcileIPPoolParams{
		ID: pool.ID, Name: pool.Name, StreamType: pool.StreamType, Status: poolStatusActive, Weight: pool.Weight,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("ippool: activate pool %s: %w", pool.ID, err)
	}
	return true, nil
}

// PublishAgentConfig writes an agent's configuration entry, which carries its addresses, their
// warmup, and the generation that tells the agent to reconnect when its pools change.
func (j *Journal) PublishAgentConfig(ctx context.Context, agentID uuid.UUID, generation int64) error {
	if agentID == uuid.Nil() {
		return errors.New("ippool: an agent configuration needs an agent ID")
	}
	if generation <= 0 {
		return errors.New("ippool: an agent configuration needs a positive generation")
	}
	addresses, err := j.store.ListIPAddressesByAgent(ctx, &agentID)
	if err != nil {
		return fmt.Errorf("ippool: list agent %s addresses: %w", agentID, err)
	}
	config := &events.EdgeAgentConfig{AgentId: agentID.String(), Generation: uint64(generation)} // #nosec G115 -- generation is positive above
	relayPools := make(map[uuid.UUID]bool)
	for _, address := range addresses {
		agentIP, err := j.agentIP(ctx, address, relayPools)
		if err != nil {
			return err
		}
		config.Ips = append(config.Ips, agentIP)
	}
	payload, err := proto.Marshal(config)
	if err != nil {
		return fmt.Errorf("ippool: encode agent %s configuration: %w", agentID, err)
	}
	if _, err := j.configs.Put(ctx, bus.AgentConfigKey(agentID), payload); err != nil {
		return fmt.Errorf("ippool: publish agent %s configuration: %w", agentID, err)
	}
	return nil
}

// RemoveAgentConfig deletes an agent's configuration entry, for an agent that was revoked.
func (j *Journal) RemoveAgentConfig(ctx context.Context, agentID uuid.UUID) error {
	if err := j.configs.Delete(ctx, bus.AgentConfigKey(agentID)); err != nil {
		return fmt.Errorf("ippool: remove agent %s configuration: %w", agentID, err)
	}
	return nil
}

// agentIP renders one address of an agent's configuration. relayPools caches, by pool, whether
// the pool is a relay pool.
func (j *Journal) agentIP(ctx context.Context, address db.IpAddress, relayPools map[uuid.UUID]bool) (*events.AgentIP, error) {
	out := &events.AgentIP{
		PublicIp:      address.IpAddress.String(),
		Status:        agentIPStatus(address.Status),
		SentToday:     uint64(address.SentToday), // #nosec G115 -- sent_today is a non-negative DB count
		SentTodayDate: addressDate(address.SentTodayDate),
	}
	if address.PoolID != nil {
		out.PoolId = address.PoolID.String()
	}
	if address.WarmupStartedAt.Valid {
		out.WarmupStartedAtUnixMs = address.WarmupStartedAt.Time.UnixMilli()
	}
	if address.WarmupScheduleID == nil {
		return out, nil
	}
	relay, err := j.inRelayPool(ctx, address, relayPools)
	if err != nil || relay {
		return out, err
	}
	schedule, err := j.warmupSchedule(ctx, *address.WarmupScheduleID)
	if err != nil {
		return nil, err
	}
	out.Warmup = schedule
	return out, nil
}

// inRelayPool reports whether the address is in a relay pool. A relay pool's IPs carry no warmup
// to their agent, whatever schedule they have: smarthosts judge a relay's credentials, not the
// sending IP (core/docs/design/delivery.md, "Smarthost relays").
func (j *Journal) inRelayPool(ctx context.Context, address db.IpAddress, relayPools map[uuid.UUID]bool) (bool, error) {
	if address.PoolID == nil {
		return false, nil
	}
	if relay, ok := relayPools[*address.PoolID]; ok {
		return relay, nil
	}
	pool, err := j.store.GetIPPool(ctx, *address.PoolID)
	if err != nil {
		return false, fmt.Errorf("ippool: read pool %s of address %s: %w", *address.PoolID, address.ID, err)
	}
	relayPools[*address.PoolID] = pool.StreamType == streamTypeRelay
	return relayPools[*address.PoolID], nil
}

// warmupSchedule reads and decodes one named schedule.
func (j *Journal) warmupSchedule(ctx context.Context, id uuid.UUID) (*events.WarmupSchedule, error) {
	if j.schedules == nil {
		return nil, ErrWarmupScheduleUnavailable
	}
	schedule, err := j.schedules.GetWarmupSchedule(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("ippool: warmup schedule %s not found", id)
	}
	if err != nil {
		return nil, fmt.Errorf("ippool: read warmup schedule %s: %w", id, err)
	}
	steps, err := decodeWarmupSteps(schedule.Steps)
	if err != nil {
		return nil, fmt.Errorf("ippool: warmup schedule %s: %w", id, err)
	}
	return &events.WarmupSchedule{Name: schedule.Name, Steps: steps}, nil
}

// warmupStep is one step of a schedule as warmup_schedules.steps stores it.
type warmupStep struct {
	Day      uint32 `json:"day"`
	DailyCap uint64 `json:"daily_cap"`
}

func decodeWarmupSteps(raw []byte) ([]*events.WarmupStep, error) {
	var steps []warmupStep
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, fmt.Errorf("decode steps: %w", err)
	}
	out := make([]*events.WarmupStep, len(steps))
	previous := uint32(0)
	for i, step := range steps {
		if step.Day == 0 || step.Day <= previous || step.DailyCap == 0 {
			return nil, errors.New("steps must have ascending days from 1 and a positive daily cap")
		}
		previous = step.Day
		out[i] = &events.WarmupStep{Day: step.Day, DailyCap: step.DailyCap}
	}
	return out, nil
}

func agentIPStatus(status string) events.AgentIPStatus {
	switch status {
	case addressStatusProvisioning:
		return events.AgentIPStatus_AGENT_IP_STATUS_PROVISIONING
	case addressStatusActive:
		return events.AgentIPStatus_AGENT_IP_STATUS_ACTIVE
	case addressStatusPaused:
		return events.AgentIPStatus_AGENT_IP_STATUS_PAUSED
	default:
		return events.AgentIPStatus_AGENT_IP_STATUS_UNSPECIFIED
	}
}

// PublishSuppression writes one suppression to the bucket agents check before a retry. A nil tenant
// is the global list.
func (j *Journal) PublishSuppression(ctx context.Context, tenantID *uuid.UUID, canonicalRecipient, reason string, feedbackCount uint64, at time.Time) error {
	if canonicalRecipient == "" {
		return errors.New("ippool: a suppression needs a canonical recipient")
	}
	payload, err := proto.Marshal(&events.SuppressedRecipient{
		Reason: reason, SuppressedAtUnixMs: at.UnixMilli(), FeedbackCount: feedbackCount,
	})
	if err != nil {
		return fmt.Errorf("ippool: encode suppression: %w", err)
	}
	if _, err := j.suppressions.Put(ctx, suppressionKey(tenantID, canonicalRecipient), payload); err != nil {
		return fmt.Errorf("ippool: publish suppression: %w", err)
	}
	return nil
}

// RemoveSuppression deletes one suppression from the bucket.
func (j *Journal) RemoveSuppression(ctx context.Context, tenantID *uuid.UUID, canonicalRecipient string) error {
	if err := j.suppressions.Delete(ctx, suppressionKey(tenantID, canonicalRecipient)); err != nil {
		return fmt.Errorf("ippool: remove suppression: %w", err)
	}
	return nil
}

func suppressionKey(tenantID *uuid.UUID, canonicalRecipient string) string {
	hash := bus.SuppressionRecipientHash(canonicalRecipient)
	if tenantID == nil {
		return bus.GlobalSuppressionKey(hash)
	}
	return bus.TenantSuppressionKey(*tenantID, hash)
}

func (j *Journal) log(ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(j.logger, ctx)
}
