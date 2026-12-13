// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/delivery/smtp"
)

// ErrReconfigured is returned by Run when the agent's configuration generation changes. Its
// grant names its pools, so the caller reconnects for a new one and runs the agent again.
var ErrReconfigured = errors.New("edge: the agent's configuration generation changed")

// AgentConfig is the agent's local configuration.
type AgentConfig struct {
	AgentID uuid.UUID
	// Binds maps each sending address the machine holds to the local address that sends as it. The
	// agent reports them all, so the control plane can assign them to it.
	Binds map[netip.Addr]netip.Addr
	// MaxConcurrent bounds the deliveries in flight on the machine, across its pools.
	MaxConcurrent int
	// MaxInFlightPerIP bounds the deliveries in flight from one IP.
	MaxInFlightPerIP int
	// FetchWait bounds how long one fetch waits for tasks.
	FetchWait time.Duration
	// TaskTimeout bounds one task's handling, including after the agent is told to stop, so that
	// stopping drains the deliveries in flight instead of abandoning them.
	TaskTimeout time.Duration
	// ReportInterval is how often the agent reports, and CountersInterval how often it saves its
	// counts.
	ReportInterval   time.Duration
	CountersInterval time.Duration
	// Version is the agent's build, which it reports.
	Version string
	// Resolver checks each IP's FCrDNS for reports; nil uses the system resolver.
	Resolver Resolver
	// Observer records delivery metrics and spans; nil creates the default instruments.
	Observer *Observer
	Logger   *slog.Logger
}

// Agent runs one fetch loop per pool its IPs are in.
type Agent struct {
	cfg      AgentConfig
	js       jetstream.JetStream
	sender   *smtp.Sender
	reports  messaging.Publisher
	holds    *Holds
	counters *Counters
	slots    *slots
	resolver Resolver
	observer *Observer
	fcrdns   fcrdnsCache
	logger   *slog.Logger
	now      func() time.Time
	// generation is the configuration generation the agent runs.
	generation atomic.Uint64

	mu    sync.Mutex
	pools map[uuid.UUID]*Pool
}

// NewAgent returns an agent that fetches through js, delivers with sender, and publishes its
// reports through reports. holds is the view sender reads, which the agent keeps current;
// counters, when set, persists each IP's sends.
func NewAgent(cfg AgentConfig, js jetstream.JetStream, sender *smtp.Sender, reports messaging.Publisher, holds *Holds, counters *Counters) (*Agent, error) {
	if err := validateAgentConfig(cfg, js, sender, reports, holds); err != nil {
		return nil, err
	}
	resolver := cfg.Resolver
	if resolver == nil {
		resolver = netResolver
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	observer, err := ensureObserver(cfg.Observer)
	if err != nil {
		return nil, err
	}
	return &Agent{
		cfg: cfg, js: js, sender: sender, reports: reports, holds: holds, counters: counters, slots: newSlots(cfg.MaxConcurrent),
		resolver: resolver, observer: observer, fcrdns: fcrdnsCache{results: make(map[netip.Addr]fcrdnsResult)},
		logger: logger.With("agent_id", cfg.AgentID.String()), now: time.Now, pools: make(map[uuid.UUID]*Pool),
	}, nil
}

// validateAgentConfig checks the agent's dependencies and bounds.
func validateAgentConfig(cfg AgentConfig, js jetstream.JetStream, sender *smtp.Sender, reports messaging.Publisher, holds *Holds) error {
	if cfg.AgentID == uuid.Nil() || js == nil || sender == nil || reports == nil || holds == nil {
		return errors.New("edge: an agent needs its ID, a JetStream context, a sender, a report publisher, and its holds")
	}
	if cfg.MaxConcurrent < 1 || cfg.MaxInFlightPerIP < 1 || cfg.FetchWait <= 0 || cfg.TaskTimeout <= 0 || cfg.ReportInterval <= 0 || cfg.CountersInterval <= 0 {
		return errors.New("edge: an agent needs positive concurrency limits, fetch wait, task timeout, and intervals")
	}
	return nil
}

// ensureObserver returns the configured observer or the default instruments.
func ensureObserver(observer *Observer) (*Observer, error) {
	if observer != nil {
		return observer, nil
	}
	created, err := NewObserver()
	if err != nil {
		return nil, fmt.Errorf("edge: create telemetry instruments: %w", err)
	}
	return created, nil
}

// Pools returns the sending state of the agent's pools, for reports and counters.
func (a *Agent) Pools() map[uuid.UUID]*Pool {
	a.mu.Lock()
	defer a.mu.Unlock()
	pools := make(map[uuid.UUID]*Pool, len(a.pools))
	for id, pool := range a.pools {
		pools[id] = pool
	}
	return pools
}

// Run watches the agent's configuration and the held workspaces, and delivers its pools' tasks,
// until ctx ends or the configuration's generation changes. It returns once every delivery in
// flight has finished.
func (a *Agent) Run(ctx context.Context) error {
	var deliveries, watches sync.WaitGroup
	// Deferred calls run last first: stop the watches and loops, wait for them, wait for the
	// deliveries in flight, and only then record the final counts.
	defer a.saveCounts()
	defer deliveries.Wait()
	defer watches.Wait()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	holdsKV, err := a.js.KeyValue(ctx, messaging.EdgeHoldsBucket)
	if err != nil {
		return fmt.Errorf("edge: open holds: %w", err)
	}
	agentsKV, err := a.js.KeyValue(ctx, messaging.EdgeAgentsBucket)
	if err != nil {
		return fmt.Errorf("edge: open agent configuration: %w", err)
	}
	holdsReady := make(chan struct{})
	watches.Go(func() {
		if err := a.holds.Watch(ctx, holdsKV, holdsReady); err != nil {
			cancel(err)
		}
	})
	select {
	case <-holdsReady:
	case <-ctx.Done():
		return context.Cause(ctx)
	}
	watches.Go(func() { a.saveCounters(ctx.Done(), a.cfg.CountersInterval) })
	watches.Go(func() { a.report(ctx, ctx.Done(), a.reports, a.cfg.ReportInterval) })
	err = a.watchConfig(ctx, agentsKV, &deliveries)
	cancel(err)
	if cause := context.Cause(ctx); !errors.Is(cause, context.Canceled) {
		return cause
	}
	return err
}

// watchConfig follows the agent's configuration entry, restarting the fetch loops when it changes,
// until ctx ends or the generation changes.
func (a *Agent) watchConfig(ctx context.Context, kv jetstream.KeyValue, deliveries *sync.WaitGroup) error {
	watcher, err := kv.Watch(ctx, messaging.AgentConfigKey(a.cfg.AgentID))
	if err != nil {
		return fmt.Errorf("edge: watch configuration: %w", err)
	}
	defer func() { _ = watcher.Stop() }()
	stopLoops := func() {}
	defer func() { stopLoops() }()
	// The control plane republishes the entry after every report, so most updates are the
	// configuration the pools already run; restarting them would interrupt every consumer.
	var running *events.EdgeAgentConfig
	for {
		select {
		case <-ctx.Done():
			return nil
		case entry, ok := <-watcher.Updates():
			if !ok {
				return fmt.Errorf("%w: configuration", errWatchEnded)
			}
			config, err := a.configOf(entry)
			if err != nil {
				return err
			}
			if config == nil || proto.Equal(config, running) {
				continue
			}
			stopLoops()
			if stopLoops, err = a.startPools(ctx, config, deliveries); err != nil {
				return err
			}
			running = config
		}
	}
}

// configOf decodes a configuration entry. It returns nil for an entry that is not a configuration,
// and ErrReconfigured for one of another generation than the agent runs.
func (a *Agent) configOf(entry jetstream.KeyValueEntry) (*events.EdgeAgentConfig, error) {
	if entry == nil || entry.Operation() != jetstream.KeyValuePut {
		return nil, nil
	}
	var config events.EdgeAgentConfig
	if err := proto.Unmarshal(entry.Value(), &config); err != nil {
		return nil, fmt.Errorf("edge: decode configuration: %w", err)
	}
	if running := a.generation.Load(); running != 0 && config.GetGeneration() != running {
		return nil, ErrReconfigured
	}
	a.generation.Store(config.GetGeneration())
	return &config, nil
}

// startPools replaces the agent's pools with the configuration's and starts their fetch loops. The
// returned function stops the loops and waits for them; deliveries they started keep running.
func (a *Agent) startPools(ctx context.Context, config *events.EdgeAgentConfig, deliveries *sync.WaitGroup) (func(), error) {
	now := a.now()
	sent := make(map[netip.Addr]uint64)
	if a.counters != nil {
		sent = a.counters.Load(now)
	}
	for _, pool := range a.Pools() {
		for ip, count := range pool.SentToday(now) {
			sent[ip] = max(sent[ip], count)
		}
	}
	configured, err := poolsOf(config, a.cfg.Binds, sent, a.cfg.MaxInFlightPerIP, now)
	if err != nil {
		return nil, err
	}
	pools := make(map[uuid.UUID]*Pool, len(configured))
	for id, ips := range configured {
		pools[id] = NewPool(now, ips)
	}
	a.mu.Lock()
	a.pools = pools
	a.mu.Unlock()
	loopCtx, cancel := context.WithCancel(ctx)
	var loops sync.WaitGroup
	for id, pool := range pools {
		loops.Go(func() { a.fetchLoop(loopCtx, id, pool, deliveries) })
	}
	a.logger.InfoContext(ctx, "edge pools started", "pools", len(pools), "generation", config.GetGeneration())
	return func() {
		cancel()
		loops.Wait()
	}, nil
}
