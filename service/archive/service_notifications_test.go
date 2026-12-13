// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package archive

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	mailnotify "corbie.sh/notify"
)

func TestEmitStatusPublishesAttemptEvent(t *testing.T) {
	transport := &captureS3NotificationPublisher{}
	notifications, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) {
		return true, nil
	})
	require.NoError(t, err)
	service := &Service{logger: slog.New(slog.DiscardHandler), notifications: notifications}
	task := &events.S3EgressTask{
		Metadata: &events.EgressMetadata{
			TaskId: "task-1", TenantId: "tenant-1", ListenerId: "listener-1", AcceptedTaskId: new("accepted-1"),
			MessageRef: "message-ref-1",
		},
		Destination: &events.S3Destination{StorageRef: "storage-1", ObjectKey: "inbound/a.eml"},
	}

	// The attempt event is the only delivery-status channel: NOTIFY_WEBHOOK
	// callbacks were removed with routing scripts.
	service.emitStatus(context.Background(), received{task: task, attempt: 2}, StorageDestination{StorageRef: "storage-1"}, StatusOutcomeDelivered, WriteResult{StatusCode: 200, BucketName: "bucket", ObjectKey: "inbound/a.eml"}, time.Time{})

	require.Equal(t, mailnotify.EventSubject("tenant-1", "listener-1", mailnotify.KindAttempt), transport.subject)
	var event StatusEvent
	require.NoError(t, json.Unmarshal(transport.body, &event))
	require.Equal(t, mailnotify.ChannelS3, event.Channel)
	require.Equal(t, "accepted-1", event.CorrelationID)
	require.Equal(t, "task-1", event.TaskID)
	require.Equal(t, "message-ref-1", event.MessageRef)
	require.Equal(t, StatusOutcomeDelivered, event.Status)
	require.EqualValues(t, 2, event.Attempt)
}

func TestEmitStatusSkipsAttemptWhenNotificationsDisabled(t *testing.T) {
	transport := &captureS3NotificationPublisher{}
	notifications, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) {
		return false, nil
	})
	require.NoError(t, err)
	service := &Service{logger: slog.New(slog.DiscardHandler), notifications: notifications}
	task := &events.S3EgressTask{Metadata: &events.EgressMetadata{
		TaskId: "task-1", TenantId: "tenant-1", ListenerId: "listener-1",
	}}

	service.emitStatus(context.Background(), received{task: task, attempt: 1}, StorageDestination{}, StatusOutcomeAttempted, WriteResult{}, time.Time{})

	require.Empty(t, transport.subject)
}

type captureS3NotificationPublisher struct {
	subject string
	body    []byte
}

func (p *captureS3NotificationPublisher) PublishBytes(_ context.Context, subject string, body []byte, _ ...messaging.PublishOption) error {
	p.subject = subject
	p.body = append([]byte(nil), body...)
	return nil
}
