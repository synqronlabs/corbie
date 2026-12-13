// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	ravenclient "github.com/synqronlabs/raven/client"
	ravenmail "github.com/synqronlabs/raven/mail"
)

// Missing mandatory remote extensions are sentinel failures so that delivery
// logs and metrics can report which extension the destination lacked without
// parsing error text.
var (
	errMissing8BitMIME   = fmt.Errorf("%w: required BODY=8BITMIME", ravenclient.ErrExtensionNotSupported)
	errMissingBinaryMIME = fmt.Errorf("%w: required BODY=BINARYMIME", ravenclient.ErrExtensionNotSupported)
	errMissingChunking   = fmt.Errorf("%w: required CHUNKING for BINARYMIME", ravenclient.ErrExtensionNotSupported)
	errMissingSMTPUTF8   = fmt.Errorf("%w: required SMTPUTF8", ravenclient.ErrExtensionNotSupported)
)

// ConnectionPool reuses SMTP connections up to per-connection message and
// idle limits. Use NewConnectionPool to construct; Close drains it.
type ConnectionPool struct {
	dialer      smtpDialer
	maxConns    int
	maxMessages int
	maxIdle     time.Duration
	conns       chan *pooledSMTPClient
	slots       chan struct{}
	mu          sync.Mutex
	closed      bool
}

type smtpDialer interface {
	Dial(context.Context) (smtpClient, error)
}

type smtpClient interface {
	SendRawWithOptions(ravenmail.Envelope, io.Reader, ravenclient.SendOptions) (*ravenclient.SendResult, error)
	HasExtension(ravenmail.Extension) bool
	GetExtensionParam(ravenmail.Extension) string
	IsTLS() bool
	Noop() error
	Quit() error
	Close() error
}

type pooledSMTPClient struct {
	client   smtpClient
	sent     int
	lastUsed time.Time
}

// NewConnectionPool returns a pool dialing up to maxConns connections,
// each sending at most maxMessages before recycle and idling at most maxIdle.
// Non-positive values take safe defaults.
func NewConnectionPool(dialer smtpDialer, maxConns, maxMessages int, maxIdle time.Duration) *ConnectionPool {
	if maxConns <= 0 {
		maxConns = 1
	}
	if maxMessages <= 0 {
		maxMessages = 1
	}
	if maxIdle <= 0 {
		maxIdle = 5 * time.Minute
	}
	return &ConnectionPool{
		dialer:      dialer,
		maxConns:    maxConns,
		maxMessages: maxMessages,
		maxIdle:     maxIdle,
		conns:       make(chan *pooledSMTPClient, maxConns),
		slots:       make(chan struct{}, maxConns),
	}
}

// SendRaw sends one message over a pooled connection, validating required
// extensions before use and recycling connections past their limits. The
// boolean reports whether the connection that sent the message used TLS; it is
// set even when the send failed after the handshake.
func (p *ConnectionPool) SendRaw(ctx context.Context, envelope ravenmail.Envelope, data io.Reader, opts ravenclient.SendOptions) (*ravenclient.SendResult, bool, error) {
	return p.sendRaw(ctx, envelope, data, opts, false)
}

// SendRawOptionalDeliveryBy sends one message like SendRaw but drops the
// envelope's DELIVERBY constraint when the remote server does not advertise
// RFC 2852. Direct-MX delivery uses it so a message stays deliverable to a
// final host that lacks the extension, while the task deadline still enforces
// the accepted window locally.
func (p *ConnectionPool) SendRawOptionalDeliveryBy(ctx context.Context, envelope ravenmail.Envelope, data io.Reader, opts ravenclient.SendOptions) (*ravenclient.SendResult, bool, error) {
	return p.sendRaw(ctx, envelope, data, opts, true)
}

func (p *ConnectionPool) sendRaw(ctx context.Context, envelope ravenmail.Envelope, data io.Reader, opts ravenclient.SendOptions, optionalDeliveryBy bool) (*ravenclient.SendResult, bool, error) {
	entry, err := p.get(ctx)
	if err != nil {
		return nil, false, err
	}
	if optionalDeliveryBy && envelope.DeliveryBy != nil && !deliveryByAcceptedBy(entry.client, envelope.DeliveryBy) {
		envelope.DeliveryBy = nil
	}
	if err := validateRequiredExtensions(entry.client, envelope, opts); err != nil {
		p.put(entry)
		return nil, false, err
	}
	tlsActive := entry.client.IsTLS()
	result, err := entry.client.SendRawWithOptions(envelope, data, opts)
	if err != nil {
		p.closeEntry(entry, false)
		return result, tlsActive, err
	}
	entry.sent++
	p.put(entry)
	return result, tlsActive, nil
}

func (p *ConnectionPool) get(ctx context.Context) (*pooledSMTPClient, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, fmt.Errorf("smtp egress connection pool is closed")
	}
	p.mu.Unlock()

	now := time.Now().UTC()
	for {
		select {
		case entry := <-p.conns:
			if p.entryUsable(entry, now) {
				return entry, nil
			}
			continue
		default:
		}
		select {
		case entry := <-p.conns:
			if p.entryUsable(entry, now) {
				return entry, nil
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		case p.slots <- struct{}{}:
			client, err := p.dialer.Dial(ctx)
			if err != nil {
				p.releaseSlot()
				return nil, err
			}
			return &pooledSMTPClient{client: client}, nil
		}
	}
}

func deliveryByAcceptedBy(client smtpClient, deliveryBy *ravenmail.DeliveryBy) bool {
	if !client.HasExtension(ravenmail.ExtDeliverBy) {
		return false
	}
	if deliveryBy.Mode != ravenmail.DeliveryByModeReturn {
		return true
	}
	// Mirror the client's server-minimum rule: an advertised minimum larger
	// than the remaining window would make raven reject the envelope, and the
	// local deadline already covers the same window.
	minimum, err := strconv.ParseInt(strings.TrimSpace(client.GetExtensionParam(ravenmail.ExtDeliverBy)), 10, 64)
	if err != nil || minimum <= 0 {
		return true
	}
	return deliveryBy.Seconds >= minimum
}

func validateRequiredExtensions(client smtpClient, envelope ravenmail.Envelope, opts ravenclient.SendOptions) error {
	switch envelope.BodyType {
	case ravenmail.BodyType8BitMIME:
		if !client.HasExtension(ravenmail.Ext8BitMIME) {
			return errMissing8BitMIME
		}
	case ravenmail.BodyTypeBinaryMIME:
		if !client.HasExtension(ravenmail.ExtBinaryMIME) {
			return errMissingBinaryMIME
		}
		if opts.PreferBDAT && !client.HasExtension(ravenmail.ExtChunking) {
			return errMissingChunking
		}
	case ravenmail.BodyType7Bit:
		// 7BIT requires no extension.
	}
	if envelope.SMTPUTF8 && !client.HasExtension(ravenmail.ExtSMTPUTF8) {
		return errMissingSMTPUTF8
	}
	return nil
}

func (p *ConnectionPool) entryUsable(entry *pooledSMTPClient, now time.Time) bool {
	if entry == nil || entry.client == nil {
		return false
	}
	if p.shouldDiscard(entry, now) {
		p.closeEntry(entry, false)
		return false
	}
	if err := entry.client.Noop(); err != nil {
		p.closeEntry(entry, false)
		return false
	}
	return true
}

func (p *ConnectionPool) put(entry *pooledSMTPClient) {
	if entry == nil || entry.client == nil {
		return
	}
	p.mu.Lock()
	closed := p.closed
	p.mu.Unlock()
	if closed || entry.sent >= p.maxMessages {
		p.closeEntry(entry, true)
		return
	}
	entry.lastUsed = time.Now().UTC()
	select {
	case p.conns <- entry:
	default:
		p.closeEntry(entry, true)
	}
}

func (p *ConnectionPool) shouldDiscard(entry *pooledSMTPClient, now time.Time) bool {
	if entry.sent >= p.maxMessages {
		return true
	}
	return !entry.lastUsed.IsZero() && now.Sub(entry.lastUsed) > p.maxIdle
}

// Close drains pooled connections and prevents further use. It is safe to
// call multiple times.
func (p *ConnectionPool) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	p.mu.Unlock()

	var err error
	for {
		select {
		case entry := <-p.conns:
			if entry != nil && entry.client != nil {
				if closeErr := entry.client.Quit(); closeErr != nil && err == nil {
					err = closeErr
				}
				p.releaseSlot()
			}
		default:
			return err
		}
	}
}

func (p *ConnectionPool) closeEntry(entry *pooledSMTPClient, graceful bool) {
	if entry == nil || entry.client == nil {
		return
	}
	if graceful {
		_ = entry.client.Quit()
	} else {
		_ = entry.client.Close()
	}
	p.releaseSlot()
}

func (p *ConnectionPool) releaseSlot() {
	select {
	case <-p.slots:
	default:
	}
}
