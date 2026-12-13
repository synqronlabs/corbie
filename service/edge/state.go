// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
)

// What the agent reads from the bus besides its pools' tasks (core/docs/design/delivery.md, "Edge
// agents"): its own configuration and the held workspaces, which it watches, and the suppression
// lists, which it looks up before a retry.

// errWatchEnded is returned when a key-value watch stops while the agent still needs it.
var errWatchEnded = errors.New("edge: a key-value watch ended")

// Holds is the agent's view of EDGE_HOLDS. It is safe for concurrent use.
type Holds struct {
	mu    sync.RWMutex
	holds map[string]*events.TenantHolds
}

// NewHolds returns an empty view.
func NewHolds() *Holds { return &Holds{holds: make(map[string]*events.TenantHolds)} }

// Holds returns the workspace's holds, or nil when it has none. The view is in memory, so it never
// fails.
func (h *Holds) Holds(_ context.Context, tenantID string) (*events.TenantHolds, error) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.holds[strings.ToLower(tenantID)], nil
}

// apply records one entry of the bucket: a put sets a workspace's holds, a delete clears them.
func (h *Holds) apply(entry jetstream.KeyValueEntry) error {
	tenantID, ok := strings.CutPrefix(entry.Key(), "holds.")
	if !ok {
		return nil
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if entry.Operation() != jetstream.KeyValuePut {
		delete(h.holds, tenantID)
		return nil
	}
	var holds events.TenantHolds
	if err := proto.Unmarshal(entry.Value(), &holds); err != nil {
		return fmt.Errorf("edge: decode holds of %s: %w", tenantID, err)
	}
	h.holds[tenantID] = &holds
	return nil
}

// Watch keeps the view current until ctx ends. ready is closed once the bucket's current entries
// are applied, before which the agent must not deliver.
func (h *Holds) Watch(ctx context.Context, kv jetstream.KeyValue, ready chan<- struct{}) error {
	watcher, err := kv.Watch(ctx, "holds.>")
	if err != nil {
		return fmt.Errorf("edge: watch holds: %w", err)
	}
	defer func() { _ = watcher.Stop() }()
	for {
		select {
		case <-ctx.Done():
			return nil
		case entry, ok := <-watcher.Updates():
			if !ok {
				return fmt.Errorf("%w: holds", errWatchEnded)
			}
			if entry == nil {
				close(ready)
				ready = nil
				continue
			}
			if err := h.apply(entry); err != nil {
				return err
			}
		}
	}
}

// Suppression looks recipients up in SUPPRESSION.
type Suppression struct {
	kv jetstream.KeyValue
}

// NewSuppression returns a lookup over the bucket.
func NewSuppression(kv jetstream.KeyValue) *Suppression { return &Suppression{kv: kv} }

// Lookup checks the global list, then the workspace's. It returns the cause, the reason stored with
// the suppression, and the number of feedback signals that recorded it.
func (s *Suppression) Lookup(ctx context.Context, tenantID uuid.UUID, canonicalRecipient string) (events.SuppressionCause, string, uint64, error) {
	hash := messaging.SuppressionRecipientHash(canonicalRecipient)
	lists := []struct {
		key   string
		cause events.SuppressionCause
	}{
		{key: messaging.GlobalSuppressionKey(hash), cause: events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST},
		{key: messaging.TenantSuppressionKey(tenantID, hash), cause: events.SuppressionCause_SUPPRESSION_CAUSE_TENANT_LIST},
	}
	for _, list := range lists {
		entry, err := s.kv.Get(ctx, list.key)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return events.SuppressionCause_SUPPRESSION_CAUSE_UNSPECIFIED, "", 0, fmt.Errorf("edge: look up suppression: %w", err)
		}
		var value events.SuppressedRecipient
		if err := proto.Unmarshal(entry.Value(), &value); err != nil {
			return events.SuppressionCause_SUPPRESSION_CAUSE_UNSPECIFIED, "", 0, fmt.Errorf("edge: decode suppression: %w", err)
		}
		return list.cause, value.GetReason(), value.GetFeedbackCount(), nil
	}
	return events.SuppressionCause_SUPPRESSION_CAUSE_UNSPECIFIED, "", 0, nil
}

// poolsOf groups the active IPs of an agent's configuration by pool, binding each public address
// to the local address binds maps it to, or to itself. sent seeds each IP's count for today; the
// count the control plane recorded is used when it is higher, as for a rebuilt agent.
func poolsOf(config *events.EdgeAgentConfig, binds map[netip.Addr]netip.Addr, sent map[netip.Addr]uint64, maxInFlight int, now time.Time) (map[uuid.UUID][]PoolIP, error) {
	pools := make(map[uuid.UUID][]PoolIP)
	today := utcDate(now)
	for _, ip := range config.GetIps() {
		if ip.GetStatus() != events.AgentIPStatus_AGENT_IP_STATUS_ACTIVE {
			continue
		}
		public, err := netip.ParseAddr(ip.GetPublicIp())
		if err != nil {
			return nil, fmt.Errorf("edge: configured ip %q: %w", ip.GetPublicIp(), err)
		}
		poolID, err := uuid.Parse(ip.GetPoolId())
		if err != nil {
			return nil, fmt.Errorf("edge: configured ip %s has pool %q: %w", public, ip.GetPoolId(), err)
		}
		bind, ok := binds[public]
		if !ok {
			bind = public
		}
		count := sent[public]
		if ip.GetSentTodayDate() == today {
			count = max(count, ip.GetSentToday())
		}
		pools[poolID] = append(pools[poolID], PoolIP{
			Public: public, Bind: bind, Schedule: scheduleOf(ip), SentToday: count, MaxInFlight: maxInFlight,
		})
	}
	return pools, nil
}

func scheduleOf(ip *events.AgentIP) Schedule {
	schedule := Schedule{StartedAt: time.UnixMilli(ip.GetWarmupStartedAtUnixMs()).UTC()}
	for _, step := range ip.GetWarmup().GetSteps() {
		schedule.Steps = append(schedule.Steps, Step{Day: step.GetDay(), DailyCap: step.GetDailyCap()})
	}
	return schedule
}
