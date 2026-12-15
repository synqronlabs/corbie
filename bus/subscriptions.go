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

const (
	// subscriptionAckWait outlasts one webhook request with room to spare; the webhooks service
	// acknowledges or schedules a retry for every event it fetches well inside it.
	subscriptionAckWait = 2 * time.Minute
	// subscriptionMaxAckPending bounds the events in flight to one subscription across every
	// replica of the webhooks service, so an endpoint that is down is not sent its whole backlog at
	// once.
	subscriptionMaxAckPending = 16
)

// SubscriptionConsumer is what one webhook subscription's consumer is built from.
type SubscriptionConsumer struct {
	ID         uuid.UUID
	TenantID   uuid.UUID
	ListenerID uuid.UUID
	// CreatedAt is when the subscription was created. Its consumer delivers from then, so events
	// published before the consumer exists are not missed, within the stream's retention.
	CreatedAt time.Time
}

// subscriptionConsumerConfig is the configuration of one subscription's consumer. It reads every
// event of the subscription's listener; the webhooks service acknowledges, without sending, the
// event types the subscription did not select.
func subscriptionConsumerConfig(sub SubscriptionConsumer) jetstream.ConsumerConfig {
	durable := SubscriptionDurableName(sub.ID.String())
	start := sub.CreatedAt.UTC()
	return jetstream.ConsumerConfig{
		Durable:       durable,
		Name:          durable,
		FilterSubject: ClientNotifyListenerWildcard(sub.TenantID.String(), sub.ListenerID.String()),
		DeliverPolicy: jetstream.DeliverByStartTimePolicy,
		OptStartTime:  &start,
		AckPolicy:     jetstream.AckExplicitPolicy,
		ReplayPolicy:  jetstream.ReplayInstantPolicy,
		AckWait:       subscriptionAckWait,
		MaxAckPending: subscriptionMaxAckPending,
	}
}

// EnsureSubscriptionConsumer creates or updates the consumer the webhooks service delivers one
// subscription's events from. It lives on the hub's CLIENT_NOTIFY, which only services read.
func (n *NotificationConsumers) EnsureSubscriptionConsumer(ctx context.Context, sub SubscriptionConsumer) error {
	config := subscriptionConsumerConfig(sub)
	if _, err := n.js.CreateOrUpdateConsumer(ctx, ClientNotifyStreamName, config); err != nil {
		return fmt.Errorf("bus: create subscription consumer %q: %w", config.Durable, err)
	}
	return nil
}

// DeleteSubscriptionConsumer removes one subscription's consumer. A consumer that does not exist
// is not an error.
func (n *NotificationConsumers) DeleteSubscriptionConsumer(ctx context.Context, subscriptionID uuid.UUID) error {
	durable := SubscriptionDurableName(subscriptionID.String())
	err := n.js.DeleteConsumer(ctx, ClientNotifyStreamName, durable)
	if err != nil && !errors.Is(err, jetstream.ErrConsumerNotFound) {
		return fmt.Errorf("bus: delete subscription consumer %q: %w", durable, err)
	}
	return nil
}

// SubscriptionConsumers returns the subscription consumers on this server's CLIENT_NOTIFY, keyed
// by subscription, each true when it carries the settings EnsureSubscriptionConsumer sets today.
// The filter subject and start time are not compared: a subscription never changes listener, and
// its creation time never changes. A stream that does not exist has none.
func (n *NotificationConsumers) SubscriptionConsumers(ctx context.Context) (map[uuid.UUID]bool, error) {
	return n.consumersByPrefix(ctx, subscriptionDurablePrefix, subscriptionConsumerCurrent)
}

// subscriptionConsumerCurrent reports whether a consumer has every setting
// EnsureSubscriptionConsumer would give it, other than its filter subject and start time.
func subscriptionConsumerCurrent(have jetstream.ConsumerConfig, subscriptionID uuid.UUID) bool {
	want := subscriptionConsumerConfig(SubscriptionConsumer{ID: subscriptionID})
	return have.Durable == want.Durable && have.DeliverPolicy == want.DeliverPolicy &&
		have.AckPolicy == want.AckPolicy && have.ReplayPolicy == want.ReplayPolicy &&
		have.AckWait == want.AckWait && have.MaxAckPending == want.MaxAckPending
}
