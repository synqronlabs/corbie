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
// served from. The control plane owns their lifecycle: a listener's consumer appears when its
// setting is first enabled and is removed only with the listener itself, so disabling the setting
// keeps the consumer's acknowledgement floor.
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

// EnsureListenerConsumer creates or updates the listener's durable consumer.
func (n *NotificationConsumers) EnsureListenerConsumer(ctx context.Context, tenantID, listenerID uuid.UUID) error {
	durable := ClientNotifyDurableName(listenerID.String())
	config := jetstream.ConsumerConfig{
		Durable:       durable,
		Name:          durable,
		FilterSubject: ClientNotifyListenerWildcard(tenantID.String(), listenerID.String()),
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		ReplayPolicy:  jetstream.ReplayInstantPolicy,
		AckWait:       notificationAckWait,
		MaxAckPending: notificationMaxAckPending,
	}
	if _, err := n.js.CreateOrUpdateConsumer(ctx, ClientNotifyStreamName, config); err != nil {
		return fmt.Errorf("bus: create notification consumer %q: %w", durable, err)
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

// RemoveListenerConsumers deletes every per-listener durable on this server's CLIENT_NOTIFY and
// reports how many it removed. The control plane calls it on the hub once consumers live on the
// client tier, to clear the ones earlier versions created where no client reads them. Consumers
// with other names are left alone. A stream that does not exist has nothing to remove.
func (n *NotificationConsumers) RemoveListenerConsumers(ctx context.Context) (int, error) {
	stream, err := n.js.Stream(ctx, ClientNotifyStreamName)
	if errors.Is(err, jetstream.ErrStreamNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("bus: open %s: %w", ClientNotifyStreamName, err)
	}
	var durables []string
	names := stream.ConsumerNames(ctx)
	for name := range names.Name() {
		if strings.HasPrefix(name, clientNotifyDurablePrefix) {
			durables = append(durables, name)
		}
	}
	if err := names.Err(); err != nil {
		return 0, fmt.Errorf("bus: list %s consumers: %w", ClientNotifyStreamName, err)
	}
	removed := 0
	for _, durable := range durables {
		err := stream.DeleteConsumer(ctx, durable)
		if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
			return removed, fmt.Errorf("bus: delete notification consumer %q: %w", durable, err)
		}
		removed++
	}
	return removed, nil
}
