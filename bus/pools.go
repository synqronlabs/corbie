// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
)

// A pool is one stream, EGRESS_<pool_id>, with work-queue retention and one durable pull consumer
// that every edge agent holding an IP in the pool shares (core/docs/design/delivery.md, "Pools and
// queues"). Pools are created at runtime, so their streams are not in the stream profile's list:
// the profile reserves one byte budget for all of them, and each pool's stream gets an equal share.
const (
	// PoolStreamPrefix starts every pool stream's name.
	PoolStreamPrefix = "EGRESS_"
	// PoolConsumerName is the durable consumer of every pool stream.
	PoolConsumerName = "edge"

	// poolAckWait is how long a task fetched by an agent stays its own without an acknowledgement.
	// An agent sends in-progress acknowledgements during long transfers, so a short wait only bounds
	// how soon a task held by an agent that died goes to another.
	poolAckWait = 2 * time.Minute
	// poolMaxAckPending bounds the tasks out at once across every agent of a pool. Each agent fetches
	// only what its IPs' warmup, throttles, and capacity allow, so this is a ceiling, not a rate.
	poolMaxAckPending = 4096
	poolMaxAge        = 48 * time.Hour
	poolMaxMsgSize    = int32(miB)
)

// ErrTooManyPools is returned when a pool stream would take the profile's egress reserve past its
// share count.
var ErrTooManyPools = errors.New("messaging: the egress reserve has no share left for another pool")

// PoolStreamName returns the name of a pool's stream.
func PoolStreamName(poolID uuid.UUID) string {
	return PoolStreamPrefix + poolID.String()
}

// PoolSubject returns the subject a pool's tasks are published to.
func PoolSubject(poolID uuid.UUID) string {
	return SMTPEgressSubjectPrefix + poolID.String()
}

// MaxPools returns how many pool streams the profile's egress reserve is shared among.
func (p StreamProfile) MaxPools() int { return p.maxPools }

// PoolStreamSpecification returns the specification of a pool's stream: work-queue retention, and
// an equal share of the profile's egress reserve.
func PoolStreamSpecification(profile StreamProfile, poolID uuid.UUID) StreamSpec {
	return StreamSpec{
		Name:            PoolStreamName(poolID),
		Subjects:        []string{PoolSubject(poolID)},
		Storage:         jetstream.FileStorage,
		Retention:       jetstream.WorkQueuePolicy,
		Replicas:        profile.replicas,
		MaxAge:          poolMaxAge,
		MaxBytes:        profile.egressReserve / int64(profile.maxPools),
		MaxMsgSize:      poolMaxMsgSize,
		DuplicateWindow: DefaultDuplicateWindow,
		Discard:         jetstream.DiscardNew,
	}
}

// PoolConsumerConfig returns the configuration of a pool's durable consumer.
func PoolConsumerConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Name:          PoolConsumerName,
		Durable:       PoolConsumerName,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       poolAckWait,
		MaxAckPending: poolMaxAckPending,
		// A task's lifetime is the agent's to enforce: a task past it becomes a terminal failure.
		MaxDeliver: -1,
	}
}

// EnsurePoolStream creates or updates a pool's stream and its durable consumer, and is safe to
// repeat. A pool that has no stream yet is refused with ErrTooManyPools when the reserve's shares
// are all taken. It is for the reconciliation that owns pools, not for runtime services.
func (c *Client) EnsurePoolStream(ctx context.Context, poolID uuid.UUID) error {
	if c == nil || c.js == nil {
		return fmt.Errorf("messaging: client is nil")
	}
	if poolID == uuid.Nil() {
		return fmt.Errorf("messaging: pool id is empty")
	}
	spec := PoolStreamSpecification(c.profile, poolID)
	if err := c.checkPoolShare(ctx, spec.Name); err != nil {
		return err
	}
	stream, err := c.js.CreateOrUpdateStream(ctx, spec.jetStreamConfig())
	if err != nil {
		return fmt.Errorf("messaging: ensure pool stream %q: %w", spec.Name, err)
	}
	if _, err := stream.CreateOrUpdateConsumer(ctx, PoolConsumerConfig()); err != nil {
		return fmt.Errorf("messaging: ensure pool consumer on %q: %w", spec.Name, err)
	}
	return nil
}

// DeletePoolStream removes a drained pool's stream and its consumer. It is idempotent, so a
// reconciliation that retries after a partial delete succeeds.
func (c *Client) DeletePoolStream(ctx context.Context, poolID uuid.UUID) error {
	if c == nil || c.js == nil {
		return fmt.Errorf("messaging: client is nil")
	}
	if poolID == uuid.Nil() {
		return fmt.Errorf("messaging: pool id is empty")
	}
	if err := c.js.DeleteStream(ctx, PoolStreamName(poolID)); err != nil && !errors.Is(err, jetstream.ErrStreamNotFound) {
		return fmt.Errorf("messaging: delete pool stream %q: %w", PoolStreamName(poolID), err)
	}
	return nil
}

// PoolStreamIDs returns the pool IDs that have a stream. A reconciliation compares it with the
// pools Postgres holds so a deleted pool's stream does not keep a share.
func (c *Client) PoolStreamIDs(ctx context.Context) ([]uuid.UUID, error) {
	if c == nil || c.js == nil {
		return nil, fmt.Errorf("messaging: client is nil")
	}
	names := c.js.StreamNames(ctx, jetstream.WithStreamListSubject(SMTPEgressSubjectPrefix+">"))
	var ids []uuid.UUID
	for name := range names.Name() {
		suffix, ok := strings.CutPrefix(name, PoolStreamPrefix)
		if !ok {
			continue
		}
		id, err := uuid.Parse(suffix)
		if err != nil {
			return nil, fmt.Errorf("messaging: pool stream %q has no pool ID: %w", name, err)
		}
		ids = append(ids, id)
	}
	if err := names.Err(); err != nil {
		return nil, fmt.Errorf("messaging: list pool streams: %w", err)
	}
	return ids, nil
}

// checkPoolShare refuses a new pool stream when the existing ones already hold every share.
func (c *Client) checkPoolShare(ctx context.Context, name string) error {
	count := 0
	names := c.js.StreamNames(ctx, jetstream.WithStreamListSubject(SMTPEgressSubjectPrefix+">"))
	for existing := range names.Name() {
		if existing == name {
			return nil
		}
		count++
	}
	if err := names.Err(); err != nil {
		return fmt.Errorf("messaging: list pool streams: %w", err)
	}
	if count >= c.profile.maxPools {
		return ErrTooManyPools
	}
	return nil
}
