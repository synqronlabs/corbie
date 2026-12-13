// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ravenclient "github.com/synqronlabs/raven/client"
	ravenmail "github.com/synqronlabs/raven/mail"
)

type fakeSMTPDialer struct {
	clients []*fakeSMTPClient
	dials   int
	block   chan struct{}
	entered chan struct{}
	tls     bool
}

func (d *fakeSMTPDialer) Dial(context.Context) (smtpClient, error) {
	d.dials++
	client := &fakeSMTPClient{block: d.block, entered: d.entered, tls: d.tls}
	d.clients = append(d.clients, client)
	return client, nil
}

type testSMTPConnectionPool struct {
	*ConnectionPool
	dialer *fakeSMTPDialer
}

func newTestSMTPConnectionPool(maxMessages int, maxIdle time.Duration) *testSMTPConnectionPool {
	dialer := &fakeSMTPDialer{}
	pool := NewConnectionPool(dialer, 2, maxMessages, maxIdle)
	return &testSMTPConnectionPool{ConnectionPool: pool, dialer: dialer}
}

type fakeSMTPClient struct {
	sends     int
	noops     int
	quits     int
	closes    int
	fail      error
	block     chan struct{}
	entered   chan struct{}
	exts      map[ravenmail.Extension]bool
	extParams map[ravenmail.Extension]string
	envelopes []ravenmail.Envelope
	tls       bool
}

func (c *fakeSMTPClient) SendRawWithOptions(envelope ravenmail.Envelope, _ io.Reader, _ ravenclient.SendOptions) (*ravenclient.SendResult, error) {
	c.sends++
	c.envelopes = append(c.envelopes, envelope)
	if c.entered != nil {
		select {
		case c.entered <- struct{}{}:
		default:
		}
	}
	if c.block != nil {
		<-c.block
	}
	if c.fail != nil {
		return nil, c.fail
	}
	return &ravenclient.SendResult{}, nil
}

func (c *fakeSMTPClient) Noop() error {
	c.noops++
	return nil
}

func (c *fakeSMTPClient) HasExtension(ext ravenmail.Extension) bool {
	return c.exts[ext]
}

func (c *fakeSMTPClient) GetExtensionParam(ext ravenmail.Extension) string {
	return c.extParams[ext]
}

func (c *fakeSMTPClient) IsTLS() bool { return c.tls }

func (c *fakeSMTPClient) Quit() error {
	c.quits++
	return nil
}

func (c *fakeSMTPClient) Close() error {
	c.closes++
	return nil
}

func TestSMTPConnectionPoolReusesConnection(t *testing.T) {
	pool := newTestSMTPConnectionPool(10, time.Minute)

	_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("a"), ravenclient.SendOptions{})
	require.NoError(t, err)
	_, _, err = pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("b"), ravenclient.SendOptions{})
	require.NoError(t, err)

	require.Len(t, pool.dialer.clients, 1)
	assert.Equal(t, 2, pool.dialer.clients[0].sends)
	assert.Equal(t, 1, pool.dialer.clients[0].noops)
}

func TestSMTPConnectionPoolClosesAtMaxMessages(t *testing.T) {
	pool := newTestSMTPConnectionPool(2, time.Minute)

	_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("a"), ravenclient.SendOptions{})
	require.NoError(t, err)
	_, _, err = pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("b"), ravenclient.SendOptions{})
	require.NoError(t, err)
	_, _, err = pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("c"), ravenclient.SendOptions{})
	require.NoError(t, err)

	require.Len(t, pool.dialer.clients, 2)
	assert.Equal(t, 1, pool.dialer.clients[0].quits)
	assert.Equal(t, 1, pool.dialer.clients[1].sends)
}

func TestSMTPConnectionPoolDiscardsIdleConnection(t *testing.T) {
	pool := newTestSMTPConnectionPool(10, time.Nanosecond)

	_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("a"), ravenclient.SendOptions{})
	require.NoError(t, err)
	time.Sleep(time.Millisecond)
	_, _, err = pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("b"), ravenclient.SendOptions{})
	require.NoError(t, err)

	require.Len(t, pool.dialer.clients, 2)
	assert.Equal(t, 1, pool.dialer.clients[0].closes)
	assert.Equal(t, 0, pool.dialer.clients[0].noops)
}

func TestSMTPConnectionPoolClosesOnSendError(t *testing.T) {
	pool := newTestSMTPConnectionPool(10, time.Minute)
	sendErr := fmt.Errorf("send failed")

	_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("a"), ravenclient.SendOptions{})
	require.NoError(t, err)
	pool.dialer.clients[0].fail = sendErr

	_, _, err = pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("b"), ravenclient.SendOptions{})
	require.ErrorIs(t, err, sendErr)

	assert.Equal(t, 1, pool.dialer.clients[0].closes)
}

func TestSMTPConnectionPoolCapsLiveConnections(t *testing.T) {
	dialer := &fakeSMTPDialer{
		block:   make(chan struct{}),
		entered: make(chan struct{}, 2),
	}
	pool := NewConnectionPool(dialer, 1, 10, time.Minute)

	firstDone := make(chan error, 1)
	go func() {
		_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("a"), ravenclient.SendOptions{})
		firstDone <- err
	}()
	<-dialer.entered

	secondDone := make(chan error, 1)
	go func() {
		_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("b"), ravenclient.SendOptions{})
		secondDone <- err
	}()

	time.Sleep(10 * time.Millisecond)
	assert.Equal(t, 1, dialer.dials)

	close(dialer.block)
	require.NoError(t, <-firstDone)
	require.NoError(t, <-secondDone)
	assert.Equal(t, 1, dialer.dials)
	assert.Equal(t, 2, dialer.clients[0].sends)
}

func TestSMTPConnectionPoolHonorsContextWhileWaitingForSlot(t *testing.T) {
	dialer := &fakeSMTPDialer{
		block:   make(chan struct{}),
		entered: make(chan struct{}, 1),
	}
	pool := NewConnectionPool(dialer, 1, 10, time.Minute)
	defer close(dialer.block)

	firstDone := make(chan error, 1)
	go func() {
		_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("a"), ravenclient.SendOptions{})
		firstDone <- err
	}()
	<-dialer.entered

	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	_, _, err := pool.SendRaw(ctx, ravenmail.Envelope{}, strings.NewReader("b"), ravenclient.SendOptions{})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, 1, dialer.dials)
}

func TestSMTPConnectionPoolRejectsUnsupportedRequiredExtensions(t *testing.T) {
	tests := []struct {
		name     string
		envelope ravenmail.Envelope
		options  ravenclient.SendOptions
		want     error
	}{
		{
			name:     "8bitmime",
			envelope: ravenmail.Envelope{BodyType: ravenmail.BodyType8BitMIME},
			want:     errMissing8BitMIME,
		},
		{
			name:     "binarymime",
			envelope: ravenmail.Envelope{BodyType: ravenmail.BodyTypeBinaryMIME},
			options:  ravenclient.SendOptions{PreferBDAT: true},
			want:     errMissingBinaryMIME,
		},
		{
			name:     "smtputf8",
			envelope: ravenmail.Envelope{SMTPUTF8: true},
			want:     errMissingSMTPUTF8,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pool := newTestSMTPConnectionPool(10, time.Minute)

			_, _, err := pool.SendRaw(context.Background(), tt.envelope, strings.NewReader("a"), tt.options)

			require.ErrorIs(t, err, ravenclient.ErrExtensionNotSupported)
			require.ErrorIs(t, err, tt.want)
			require.Len(t, pool.dialer.clients, 1)
			assert.Zero(t, pool.dialer.clients[0].sends)
			assert.Zero(t, pool.dialer.clients[0].closes)
			assert.Zero(t, pool.dialer.clients[0].quits)
		})
	}
}

func TestSMTPConnectionPoolDropsOptionalDeliveryByWhenUnsupported(t *testing.T) {
	pool := newTestSMTPConnectionPool(10, time.Minute)
	envelope := ravenmail.Envelope{DeliveryBy: &ravenmail.DeliveryBy{Seconds: 300, Mode: ravenmail.DeliveryByModeReturn}}

	_, _, err := pool.SendRawOptionalDeliveryBy(context.Background(), envelope, strings.NewReader("a"), ravenclient.SendOptions{})

	require.NoError(t, err)
	require.Len(t, pool.dialer.clients, 1)
	require.Len(t, pool.dialer.clients[0].envelopes, 1)
	assert.Nil(t, pool.dialer.clients[0].envelopes[0].DeliveryBy)
	assert.NotNil(t, envelope.DeliveryBy, "the caller's envelope must not be mutated")
}

func TestSMTPConnectionPoolSendsOptionalDeliveryByWhenAdvertised(t *testing.T) {
	pool := newTestSMTPConnectionPool(10, time.Minute)
	_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("prime"), ravenclient.SendOptions{})
	require.NoError(t, err)
	pool.dialer.clients[0].exts = map[ravenmail.Extension]bool{ravenmail.ExtDeliverBy: true}
	deliveryBy := &ravenmail.DeliveryBy{Seconds: 300, Mode: ravenmail.DeliveryByModeReturn}

	_, _, err = pool.SendRawOptionalDeliveryBy(context.Background(), ravenmail.Envelope{DeliveryBy: deliveryBy}, strings.NewReader("a"), ravenclient.SendOptions{})

	require.NoError(t, err)
	require.Len(t, pool.dialer.clients[0].envelopes, 2)
	assert.Equal(t, deliveryBy, pool.dialer.clients[0].envelopes[1].DeliveryBy)
}

func TestSMTPConnectionPoolDropsOptionalDeliveryByBelowServerMinimum(t *testing.T) {
	pool := newTestSMTPConnectionPool(10, time.Minute)
	_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("prime"), ravenclient.SendOptions{})
	require.NoError(t, err)
	pool.dialer.clients[0].exts = map[ravenmail.Extension]bool{ravenmail.ExtDeliverBy: true}
	pool.dialer.clients[0].extParams = map[ravenmail.Extension]string{ravenmail.ExtDeliverBy: "600"}

	_, _, err = pool.SendRawOptionalDeliveryBy(context.Background(), ravenmail.Envelope{
		DeliveryBy: &ravenmail.DeliveryBy{Seconds: 300, Mode: ravenmail.DeliveryByModeReturn},
	}, strings.NewReader("a"), ravenclient.SendOptions{})

	require.NoError(t, err)
	require.Len(t, pool.dialer.clients[0].envelopes, 2)
	assert.Nil(t, pool.dialer.clients[0].envelopes[1].DeliveryBy)
}

func TestSMTPConnectionPoolKeepsRequiredDeliveryBy(t *testing.T) {
	pool := newTestSMTPConnectionPool(10, time.Minute)
	deliveryBy := &ravenmail.DeliveryBy{Seconds: 300, Mode: ravenmail.DeliveryByModeReturn}

	_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{DeliveryBy: deliveryBy}, strings.NewReader("a"), ravenclient.SendOptions{})

	require.NoError(t, err)
	require.Len(t, pool.dialer.clients[0].envelopes, 1)
	assert.Equal(t, deliveryBy, pool.dialer.clients[0].envelopes[0].DeliveryBy)
}

func TestSMTPConnectionPoolSendsWhenRequiredExtensionsSupported(t *testing.T) {
	pool := newTestSMTPConnectionPool(10, time.Minute)
	_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("prime"), ravenclient.SendOptions{})
	require.NoError(t, err)
	pool.dialer.clients[0].exts = map[ravenmail.Extension]bool{
		ravenmail.Ext8BitMIME:   true,
		ravenmail.ExtBinaryMIME: true,
		ravenmail.ExtChunking:   true,
		ravenmail.ExtSMTPUTF8:   true,
	}

	_, _, err = pool.SendRaw(context.Background(), ravenmail.Envelope{
		BodyType: ravenmail.BodyTypeBinaryMIME,
		SMTPUTF8: true,
	}, strings.NewReader("a"), ravenclient.SendOptions{PreferBDAT: true})

	require.NoError(t, err)
	assert.Equal(t, 2, pool.dialer.clients[0].sends)
}

func TestSMTPConnectionPoolReportsTLSOfTheConnectionThatSent(t *testing.T) {
	pool := newTestSMTPConnectionPool(1, time.Minute)
	pool.dialer.tls = true

	_, tlsActive, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("a"), ravenclient.SendOptions{})
	require.NoError(t, err)
	assert.True(t, tlsActive)

	// The first connection is recycled at its message limit, so the second send uses a fresh
	// plaintext connection and must report that session's state, not the first's.
	pool.dialer.tls = false
	_, tlsActive, err = pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("b"), ravenclient.SendOptions{})
	require.NoError(t, err)
	assert.False(t, tlsActive)
	require.Len(t, pool.dialer.clients, 2)
}

func TestSMTPConnectionPoolReportsTLSWhenTheSendFailsAfterTheHandshake(t *testing.T) {
	pool := newTestSMTPConnectionPool(10, time.Minute)
	pool.dialer.tls = true
	_, _, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("a"), ravenclient.SendOptions{})
	require.NoError(t, err)

	pool.dialer.clients[0].fail = fmt.Errorf("connection lost after the handshake")
	_, tlsActive, err := pool.SendRaw(context.Background(), ravenmail.Envelope{}, strings.NewReader("b"), ravenclient.SendOptions{})

	require.Error(t, err)
	assert.True(t, tlsActive, "a failed send still reports the TLS state it used")
}
