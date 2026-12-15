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

// notificationAckWait is how long an unacknowledged event stays with a client before redelivery.
const notificationAckWait = 30 * time.Second

// notificationMaxAckPending bounds how many events a client that stops acknowledging can hold.
const notificationMaxAckPending = 256

// NotificationConsumers manages the per-listener durable consumers client notification reads are
// served from. Postgres says which listeners have one: the control plane creates a listener's
// consumer when its setting is first enabled, and its convergence pass recreates a lost one and
// removes one whose listener is gone. Disabling the setting keeps the consumer, and with it the
// acknowledgement floor.
//
// Clients read from the client tier's mirror of CLIENT_NOTIFY, so where a tier is deployed the
// handle must be the tier's: a consumer on the hub's stream is one no client can reach.
type NotificationConsumers struct {
	js jetstream.JetStream
}

// NewNotificationConsumers returns the JetStream-backed consumer manager.
func NewNotificationConsumers(js jetstream.JetStream) (*NotificationConsumers, error) {
	if js == nil {
		return nil, errors.New("bus: a jetstream handle is required for notification consumers")
	}
	return &NotificationConsumers{js: js}, nil
}

// listenerConsumerConfig is the configuration of one listener's consumer.
func listenerConsumerConfig(tenantID, listenerID uuid.UUID) jetstream.ConsumerConfig {
	durable := ClientNotifyDurableName(listenerID.String())
	return jetstream.ConsumerConfig{
		Durable:       durable,
		Name:          durable,
		FilterSubject: ClientNotifyListenerWildcard(tenantID.String(), listenerID.String()),
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		ReplayPolicy:  jetstream.ReplayInstantPolicy,
		AckWait:       notificationAckWait,
		MaxAckPending: notificationMaxAckPending,
	}
}

// EnsureListenerConsumer creates or updates the listener's durable consumer.
func (n *NotificationConsumers) EnsureListenerConsumer(ctx context.Context, tenantID, listenerID uuid.UUID) error {
	config := listenerConsumerConfig(tenantID, listenerID)
	if _, err := n.js.CreateOrUpdateConsumer(ctx, ClientNotifyStreamName, config); err != nil {
		return fmt.Errorf("bus: create notification consumer %q: %w", config.Durable, err)
	}
	return nil
}

// DeleteListenerConsumer removes the listener's durable consumer. A consumer that does not exist is
// not an error: a listener that never enabled notifications never had one.
func (n *NotificationConsumers) DeleteListenerConsumer(ctx context.Context, listenerID uuid.UUID) error {
	durable := ClientNotifyDurableName(listenerID.String())
	err := n.js.DeleteConsumer(ctx, ClientNotifyStreamName, durable)
	if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		return fmt.Errorf("bus: delete notification consumer %q: %w", durable, err)
	}
	return nil
}

// ListenerConsumers returns the per-listener consumers on this server's CLIENT_NOTIFY, keyed by
// listener, each true when it carries the settings EnsureListenerConsumer sets today. The filter
// subject is not compared: a listener never changes workspace, so it is fixed when the consumer is
// created. Consumers with other names are left out. A stream that does not exist has none.
func (n *NotificationConsumers) ListenerConsumers(ctx context.Context) (map[uuid.UUID]bool, error) {
	return n.consumersByPrefix(ctx, clientNotifyDurablePrefix, listenerConsumerCurrent)
}

// consumersByPrefix lists the consumers on CLIENT_NOTIFY named prefix followed by an id, keyed by
// that id, each with whether current reports its settings up to date.
func (n *NotificationConsumers) consumersByPrefix(ctx context.Context, prefix string, current func(jetstream.ConsumerConfig, uuid.UUID) bool) (map[uuid.UUID]bool, error) {
	stream, err := n.js.Stream(ctx, ClientNotifyStreamName)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return map[uuid.UUID]bool{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("bus: open %s: %w", ClientNotifyStreamName, err)
	}
	found := make(map[uuid.UUID]bool)
	infos := stream.ListConsumers(ctx)
	for info := range infos.Info() {
		suffix, ok := strings.CutPrefix(info.Name, prefix)
		if !ok {
			continue
		}
		id, err := uuid.Parse(suffix)
		if err != nil {
			continue
		}
		found[id] = current(info.Config, id)
	}
	if err := infos.Err(); err != nil {
		return nil, fmt.Errorf("bus: list %s consumers: %w", ClientNotifyStreamName, err)
	}
	return found, nil
}

// listenerConsumerCurrent reports whether a consumer has every setting EnsureListenerConsumer
// would give it, other than the filter subject.
func listenerConsumerCurrent(have jetstream.ConsumerConfig, listenerID uuid.UUID) bool {
	want := listenerConsumerConfig(uuid.Nil(), listenerID)
	return have.Durable == want.Durable && have.DeliverPolicy == want.DeliverPolicy &&
		have.AckPolicy == want.AckPolicy && have.ReplayPolicy == want.ReplayPolicy &&
		have.AckWait == want.AckWait && have.MaxAckPending == want.MaxAckPending
}

// RemoveListenerConsumers deletes every per-listener durable on this server's CLIENT_NOTIFY and
// reports how many it removed. The control plane calls it on the hub once consumers live on the
// client tier, to clear the ones earlier versions created where no client reads them. Consumers
// with other names are left alone. A stream that does not exist has nothing to remove. A consumer
// that cannot be removed does not hold back the others; every failure is returned.
func (n *NotificationConsumers) RemoveListenerConsumers(ctx context.Context) (int, error) {
	found, err := n.ListenerConsumers(ctx)
	if err != nil {
		return 0, err
	}
	removed := 0
	var failures []error
	for id := range found {
		if err := ctx.Err(); err != nil {
			return removed, errors.Join(append(failures, err)...)
		}
		if err := n.DeleteListenerConsumer(ctx, id); err != nil {
			failures = append(failures, err)
			continue
		}
		removed++
	}
	return removed, errors.Join(failures...)
}
