// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	messaging "corbie.sh/bus"
)

// fakeBytesPublisher records the publishes it is asked to make.
type fakeBytesPublisher struct {
	subjects [][]byte
	subject  []string
	err      error
	calls    int
}

func (f *fakeBytesPublisher) PublishBytes(_ context.Context, subject string, data []byte, _ ...messaging.PublishOption) error {
	f.calls++
	f.subject = append(f.subject, subject)
	f.subjects = append(f.subjects, append([]byte(nil), data...))
	return f.err
}

func alwaysEnabled(context.Context, string, string) (bool, error) { return true, nil }

func TestEventSubjectUsesListenerScopeAndKind(t *testing.T) {
	require.Equal(t, "tenant.tenant-1.listener.listener-2.events.accepted", EventSubject("tenant-1", "listener-2", KindAccepted))
	require.Equal(t, "tenant.tenant-1.listener.listener-2.events.attempt", EventSubject("tenant-1", "listener-2", KindAttempt))
}

func TestPublisherPublishesToTheListenerSubjectWhenEnabled(t *testing.T) {
	t.Parallel()

	transport := &fakeBytesPublisher{}
	publisher, err := NewPublisher(transport, alwaysEnabled)
	require.NoError(t, err)

	require.NoError(t, publisher.Publish(context.Background(), "tenant-1", "listener-2", KindAccepted, "event-1", []byte(`{"ok":true}`)))

	require.Len(t, transport.subject, 1)
	assert.Equal(t, "tenant.tenant-1.listener.listener-2.events.accepted", transport.subject[0])
	assert.JSONEq(t, `{"ok":true}`, string(transport.subjects[0]))
}

func TestPublisherPublishesNothingWhileTheSettingIsDisabled(t *testing.T) {
	t.Parallel()

	transport := &fakeBytesPublisher{}
	disabled := func(context.Context, string, string) (bool, error) { return false, nil }
	publisher, err := NewPublisher(transport, disabled)
	require.NoError(t, err)

	// A disabled listener is not an error: producers publish unconditionally and
	// the gate keeps events out of a subject no client can read.
	require.NoError(t, publisher.Publish(context.Background(), "tenant-1", "listener-2", KindAttempt, "event-1", []byte(`{}`)))
	assert.Zero(t, transport.calls)
}

func TestPublisherReportsSettingAndTransportFailures(t *testing.T) {
	t.Parallel()

	lookupFailure, err := NewPublisher(&fakeBytesPublisher{}, func(context.Context, string, string) (bool, error) {
		return false, errors.New("database unavailable")
	})
	require.NoError(t, err)
	err = lookupFailure.Publish(context.Background(), "tenant-1", "listener-2", KindAccepted, "event-1", []byte(`{}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "database unavailable")

	transportFailure, err := NewPublisher(&fakeBytesPublisher{err: errors.New("jetstream unavailable")}, alwaysEnabled)
	require.NoError(t, err)
	err = transportFailure.Publish(context.Background(), "tenant-1", "listener-2", KindAccepted, "event-1", []byte(`{}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "jetstream unavailable")
}

func TestPublisherRequiresIdentifiersAndABody(t *testing.T) {
	t.Parallel()

	publisher, err := NewPublisher(&fakeBytesPublisher{}, alwaysEnabled)
	require.NoError(t, err)

	require.Error(t, publisher.Publish(context.Background(), "", "listener-2", KindAccepted, "event-1", []byte(`{}`)))
	require.Error(t, publisher.Publish(context.Background(), "tenant-1", "", KindAccepted, "event-1", []byte(`{}`)))
	require.Error(t, publisher.Publish(context.Background(), "tenant-1", "listener-2", KindAccepted, "event-1", nil))
}

func TestNewPublisherRequiresItsDependencies(t *testing.T) {
	t.Parallel()

	_, err := NewPublisher(nil, alwaysEnabled)
	require.Error(t, err)

	_, err = NewPublisher(&fakeBytesPublisher{}, nil)
	require.Error(t, err)
}
