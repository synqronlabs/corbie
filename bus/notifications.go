// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package bus

import (
	"context"
	"errors"
	"fmt"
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
