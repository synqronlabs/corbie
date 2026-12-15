// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"fmt"
	"strings"

	messaging "corbie.sh/bus"
)

// Event kinds published on a listener's notification subject. They are separate
// subjects rather than one stream of mixed events so a client can subscribe to
// acceptance or delivery attempts independently.
const (
	// KindAccepted carries a message the listener accepted.
	KindAccepted = "accepted"
	// KindAttempt carries one delivery attempt for an accepted message.
	KindAttempt = "attempt"
	// KindFault reports that an MTA listener's routing script faulted and the
	// message was deferred, so no accepted event exists to carry the fault.
	KindFault = "fault"
)

// Egress channels reported in an attempt event body. A listener's message can
// spawn one task per side-effect action, so the channel tells a client which
// worker produced the status.
const (
	// ChannelSMTP is an smtp-egress delivery attempt.
	ChannelSMTP = "smtp"
	// ChannelS3 is an s3-egress object-store attempt.
	ChannelS3 = "s3"
)

// AttemptEventID returns the stable dedupe identity for one egress attempt
// status. It is stable across retries so a republished status does not appear
// twice inside the stream's duplicate window.
func AttemptEventID(taskID string, attempt uint64, status string) string {
	return fmt.Sprintf("%s:%d:%s", strings.TrimSpace(taskID), attempt, strings.TrimSpace(status))
}

// EventSubject returns the notification subject for one listener and event kind.
func EventSubject(tenantID, listenerID, kind string) string {
	return messaging.ClientNotifyListenerSubject(tenantID, listenerID) + "." + strings.TrimSpace(kind)
}

// BytesPublisher publishes an already-encoded notification body. It is the slice
// of the messaging client this package needs, so callers can pass their existing
// client without widening the repository's publisher interface.
type BytesPublisher interface {
	PublishBytes(ctx context.Context, subject string, data []byte, opts ...messaging.PublishOption) error
}

// NotificationsEnabled reports whether one listener currently publishes client
// notifications: while its notifications are enabled or it has a webhook
// subscription. Producers pass a lookup over the listener row.
type NotificationsEnabled func(ctx context.Context, tenantID, listenerID string) (bool, error)

// ProducerOptions configures acceptance-event publishing in an SMTP producer.
type ProducerOptions struct {
	Builder   *Builder
	Publisher *Publisher
}

// Publisher publishes client notification events.
//
// The enabled check lives here rather than at each call site so every producer
// behaves the same way: publishing for a listener with notifications disabled and
// no webhook subscription would put events in the stream that no one reads.
type Publisher struct {
	publisher BytesPublisher
	enabled   NotificationsEnabled
}

// NewPublisher returns a publisher over the given transport and setting lookup.
func NewPublisher(publisher BytesPublisher, enabled NotificationsEnabled) (*Publisher, error) {
	if publisher == nil {
		return nil, fmt.Errorf("mail notification publisher is required")
	}
	if enabled == nil {
		return nil, fmt.Errorf("mail notification listener setting lookup is required")
	}
	return &Publisher{publisher: publisher, enabled: enabled}, nil
}

// Attempt names one delivery attempt's status: the task's tenant, listener, and ID, the attempt
// number, and the status it reached.
type Attempt struct {
	TenantID, ListenerID, TaskID string
	Number                       uint64
	Status                       string
}

// PublishAttempt publishes one egress worker's status body as an attempt event.
// The event identity is derived from the task, attempt, and status so a retried
// worker republishes the same event rather than a duplicate.
func (p *Publisher) PublishAttempt(ctx context.Context, attempt Attempt, body []byte) error {
	return p.Publish(ctx, attempt.TenantID, attempt.ListenerID, KindAttempt, AttemptEventID(attempt.TaskID, attempt.Number, attempt.Status), body)
}

// Publish sends one event when the listener's notifications are enabled. A
// disabled listener is not an error: producers call this unconditionally.
//
// Callers treat a returned error as non-fatal and log it. Notification delivery
// is a side channel, so failing it must never fail the mail operation that
// produced the event.
func (p *Publisher) Publish(ctx context.Context, tenantID, listenerID, kind, eventID string, body []byte) error {
	tenantID = strings.TrimSpace(tenantID)
	listenerID = strings.TrimSpace(listenerID)
	if tenantID == "" || listenerID == "" {
		return fmt.Errorf("mail notification publish requires a tenant and listener")
	}
	if len(body) == 0 {
		return fmt.Errorf("mail notification body is empty")
	}

	enabled, err := p.enabled(ctx, tenantID, listenerID)
	if err != nil {
		return fmt.Errorf("read listener notification setting: %w", err)
	}
	if !enabled {
		return nil
	}

	var opts []messaging.PublishOption
	if eventID = strings.TrimSpace(eventID); eventID != "" {
		// A retried producer must not duplicate the event inside the stream's
		// duplicate window, the same way the egress task paths dedupe.
		opts = append(opts, messaging.WithMessageID(eventID))
	}
	if err := p.publisher.PublishBytes(ctx, EventSubject(tenantID, listenerID, kind), body, opts...); err != nil {
		return fmt.Errorf("publish %s notification for listener %s: %w", kind, listenerID, err)
	}
	return nil
}
