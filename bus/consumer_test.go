package bus

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAckPendingForConcurrency(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		concurrency int
		want        int
	}{
		"zero clamps to one": {concurrency: 0, want: 2},
		"negative clamps":    {concurrency: -4, want: 2},
		"one doubles":        {concurrency: 1, want: 2},
		"default doubles":    {concurrency: 16, want: 32},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, AckPendingForConcurrency(tc.concurrency))
		})
	}
}

func TestAckKeepAliveInterval(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		ackWait time.Duration
		want    time.Duration
	}{
		"short window stays inside it": {ackWait: 900 * time.Millisecond, want: 300 * time.Millisecond},
		"one second uses a third":      {ackWait: time.Second, want: time.Second / 3},
		"two seconds floors":           {ackWait: 2 * time.Second, want: time.Second},
		"thirds":                       {ackWait: 9 * time.Second, want: 3 * time.Second},
		"default smtp egress":          {ackWait: 900 * time.Second, want: 300 * time.Second},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			interval := ackKeepAliveInterval(tc.ackWait)
			assert.Equal(t, tc.want, interval)
			assert.Less(t, interval, tc.ackWait, "keep-alive must fire before the ack window closes")
		})
	}
}

type keepAliveMessage struct {
	jetstream.Msg
	inProgress atomic.Int64
}

func (m *keepAliveMessage) InProgress() error {
	m.inProgress.Add(1)
	return nil
}

func TestStartAckKeepAliveExtendsAckWindow(t *testing.T) {
	msg := &keepAliveMessage{}
	stop := startAckKeepAlive(msg, 3*time.Second)
	t.Cleanup(stop)

	require.Eventually(t, func() bool {
		return msg.inProgress.Load() >= 1
	}, 2*time.Second, 25*time.Millisecond)

	stop()
	after := msg.inProgress.Load()
	require.Never(t, func() bool {
		return msg.inProgress.Load() > after
	}, 700*time.Millisecond, 25*time.Millisecond)
}

func TestStartAckKeepAliveDisabledWithoutAckWait(t *testing.T) {
	for _, ackWait := range []time.Duration{0, -time.Second, time.Nanosecond} {
		msg := &keepAliveMessage{}
		stop := startAckKeepAlive(msg, ackWait)
		stop()
		assert.Zero(t, msg.inProgress.Load())
	}
}

func TestSupervisedConsumerDispatchBoundsConcurrency(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const concurrency = 3
	const total = 10
	c := &supervisedConsumer{
		ctx: ctx,
		sem: make(chan struct{}, concurrency),
	}

	started := make(chan struct{}, total)
	release := make(chan struct{})
	var running atomic.Int32
	var peak atomic.Int32
	dispatched := make(chan struct{})
	go func() {
		for range total {
			c.dispatch(&keepAliveMessage{}, 0, func() {
				current := running.Add(1)
				for {
					high := peak.Load()
					if current <= high || peak.CompareAndSwap(high, current) {
						break
					}
				}
				started <- struct{}{}
				<-release
				running.Add(-1)
			})
		}
		close(dispatched)
	}()

	for i := range concurrency {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatalf("only %d handlers started", i)
		}
	}
	select {
	case <-started:
		t.Fatal("dispatch ran more handlers than its concurrency bound")
	case <-time.After(100 * time.Millisecond):
	}

	close(release)
	select {
	case <-dispatched:
	case <-time.After(2 * time.Second):
		t.Fatal("dispatch loop did not complete")
	}
	c.wg.Wait()
	assert.Equal(t, int32(concurrency), peak.Load())
}

func TestSupervisedConsumerDispatchDeclinesAfterStopping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := &supervisedConsumer{ctx: ctx, sem: make(chan struct{}, 1)}
	c.stopping = true

	ran := make(chan struct{}, 1)
	accepted := c.dispatch(&keepAliveMessage{}, 0, func() { ran <- struct{}{} })
	assert.False(t, accepted, "dispatch must decline work after the consumer begins shutdown")
	select {
	case <-ran:
		t.Fatal("dispatch ran work after the consumer began shutdown")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSupervisedConsumerClosedWaitsForHandlers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	c := &supervisedConsumer{
		client: &Client{},
		ctx:    ctx,
		cancel: cancel,
		sem:    make(chan struct{}, 1),
		errors: make(chan consumerError, 1),
		closed: make(chan struct{}),
	}
	go c.run()

	started := make(chan struct{})
	release := make(chan struct{})
	require.True(t, c.dispatch(&keepAliveMessage{}, 0, func() {
		close(started)
		<-release
	}))
	<-started

	cancel()
	select {
	case <-c.closed:
		t.Fatal("Closed reported completion while a handler was still running")
	case <-time.After(50 * time.Millisecond):
	}

	close(release)
	select {
	case <-c.closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Closed did not close after the handler finished")
	}
}
