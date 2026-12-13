// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package tlsreload provides atomic, validated TLS certificate rotation.
package tlsreload

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const (
	certificatePEMKey = "certificate_pem"
	privateKeyPEMKey  = "private_key_pem"
	instrumentation   = "corbie.sh/tlsreload"
)

// SecretLoader reads the secret object containing certificate_pem and
// private_key_pem fields.
type SecretLoader func(context.Context) (map[string]any, error)

// Options configures a certificate reloader.
type Options struct {
	Hostname        string
	RefreshInterval time.Duration
	LoadSecret      SecretLoader
	Logger          *slog.Logger
	Tracer          trace.Tracer
}

type certificateState struct {
	certificate tls.Certificate
	leaf        *x509.Certificate
}

// Reloader owns an immutable TLS config backed by an atomically replaced
// certificate.
type Reloader struct {
	hostname        string
	refreshInterval time.Duration
	loadSecret      SecretLoader
	logger          *slog.Logger
	tracer          trace.Tracer
	tlsConfig       *tls.Config
	current         atomic.Pointer[certificateState]

	lifecycleMu sync.Mutex
	started     bool
	closed      bool
	cancel      context.CancelFunc
	done        chan struct{}
}

// New loads and validates the initial certificate. It does not start the
// refresh loop; callers should call Start after the owning service is ready.
func New(ctx context.Context, opts Options) (*Reloader, error) {
	hostname := strings.TrimSuffix(strings.TrimSpace(opts.Hostname), ".")
	if hostname == "" {
		return nil, fmt.Errorf("tls certificate hostname must not be empty")
	}
	if opts.RefreshInterval <= 0 {
		return nil, fmt.Errorf("tls certificate refresh interval must be positive")
	}
	if opts.LoadSecret == nil {
		return nil, fmt.Errorf("tls certificate secret loader is nil")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Tracer == nil {
		opts.Tracer = otel.Tracer(instrumentation)
	}

	r := &Reloader{
		hostname:        hostname,
		refreshInterval: opts.RefreshInterval,
		loadSecret:      opts.LoadSecret,
		logger:          opts.Logger,
		tracer:          opts.Tracer,
		done:            make(chan struct{}),
	}
	state, err := r.load(ctx, true)
	if err != nil {
		return nil, err
	}
	r.current.Store(state)
	r.tlsConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			current := r.current.Load()
			if current == nil {
				return nil, fmt.Errorf("tls certificate is unavailable")
			}
			return &current.certificate, nil
		},
	}
	r.logger.Info("loaded initial tls certificate",
		"hostname", r.hostname,
		"not_after", state.leaf.NotAfter.UTC().Format(time.RFC3339),
	)
	return r, nil
}

// TLSConfig returns the config whose GetCertificate callback observes
// successful rotations atomically.
func (r *Reloader) TLSConfig() *tls.Config {
	if r == nil {
		return nil
	}
	return r.tlsConfig
}

// Start begins periodic refresh and stops when ctx is cancelled or Close is
// called. Repeated calls have no effect.
func (r *Reloader) Start(ctx context.Context) {
	if r == nil {
		return
	}
	r.lifecycleMu.Lock()
	if r.started || r.closed {
		r.lifecycleMu.Unlock()
		return
	}
	r.started = true
	refreshCtx, cancel := context.WithCancel(ctx)
	r.cancel = cancel
	r.lifecycleMu.Unlock()

	go r.run(refreshCtx)
}

// Close stops the refresh loop and waits for it to exit.
func (r *Reloader) Close() {
	if r == nil {
		return
	}
	r.lifecycleMu.Lock()
	if r.closed {
		done := r.done
		started := r.started
		r.lifecycleMu.Unlock()
		if started {
			<-done
		}
		return
	}
	r.closed = true
	cancel := r.cancel
	started := r.started
	done := r.done
	r.lifecycleMu.Unlock()

	if cancel != nil {
		cancel()
	}
	if started {
		<-done
	}
}

// Done is closed after a started refresh loop exits.
func (r *Reloader) Done() <-chan struct{} {
	if r == nil {
		closed := make(chan struct{})
		close(closed)
		return closed
	}
	return r.done
}

func (r *Reloader) run(ctx context.Context) {
	defer close(r.done)
	ticker := time.NewTicker(r.refreshInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := r.refresh(ctx); err != nil && ctx.Err() == nil {
				r.logger.Warn("failed to refresh tls certificate; retaining current certificate",
					"hostname", r.hostname,
					"err", err,
				)
			}
		}
	}
}

func (r *Reloader) refresh(ctx context.Context) error {
	state, err := r.load(ctx, false)
	if err != nil {
		return err
	}
	current := r.current.Load()
	if current != nil && sameCertificateChain(current.certificate, state.certificate) {
		return nil
	}
	r.current.Store(state)
	r.logger.Info("rotated tls certificate",
		"hostname", r.hostname,
		"not_after", state.leaf.NotAfter.UTC().Format(time.RFC3339),
	)
	return nil
}

func sameCertificateChain(first, second tls.Certificate) bool {
	if len(first.Certificate) != len(second.Certificate) {
		return false
	}
	for index := range first.Certificate {
		if !bytes.Equal(first.Certificate[index], second.Certificate[index]) {
			return false
		}
	}
	return true
}

func (r *Reloader) load(ctx context.Context, initial bool) (*certificateState, error) {
	ctx, span := r.tracer.Start(ctx, "smtp.tls_certificate.load", trace.WithAttributes(
		attribute.String("corbie.smtp.tls_hostname", r.hostname),
		attribute.Bool("corbie.smtp.tls_initial_load", initial),
	))
	defer span.End()

	secretData, err := r.loadSecret(ctx)
	if err != nil {
		err = fmt.Errorf("read tls certificate secret: %w", err)
		recordError(span, err)
		return nil, err
	}
	state, err := certificateFromSecret(secretData, r.hostname, time.Now())
	if err != nil {
		err = fmt.Errorf("validate tls certificate secret: %w", err)
		recordError(span, err)
		return nil, err
	}
	span.SetAttributes(
		attribute.Bool("corbie.smtp.tls_certificate_valid", true),
		attribute.String("corbie.smtp.tls_certificate_not_after", state.leaf.NotAfter.UTC().Format(time.RFC3339)),
	)
	return state, nil
}

func certificateFromSecret(secretData map[string]any, hostname string, now time.Time) (*certificateState, error) {
	certificatePEM, err := secretBytes(secretData, certificatePEMKey)
	if err != nil {
		return nil, err
	}
	privateKeyPEM, err := secretBytes(secretData, privateKeyPEMKey)
	if err != nil {
		return nil, err
	}

	keyPair, err := tls.X509KeyPair(certificatePEM, privateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("load x509 key pair: %w", err)
	}
	if len(keyPair.Certificate) == 0 {
		return nil, fmt.Errorf("x509 key pair contains no certificates")
	}
	leaf, err := x509.ParseCertificate(keyPair.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("parse leaf certificate: %w", err)
	}
	if now.Before(leaf.NotBefore) {
		return nil, fmt.Errorf("leaf certificate is not valid before %s", leaf.NotBefore.UTC().Format(time.RFC3339))
	}
	if !now.Before(leaf.NotAfter) {
		return nil, fmt.Errorf("leaf certificate expired at %s", leaf.NotAfter.UTC().Format(time.RFC3339))
	}
	if err := leaf.VerifyHostname(hostname); err != nil {
		return nil, fmt.Errorf("leaf certificate does not cover listener hostname %q: %w", hostname, err)
	}
	keyPair.Leaf = leaf
	return &certificateState{certificate: keyPair, leaf: leaf}, nil
}

func secretBytes(secretData map[string]any, key string) ([]byte, error) {
	value, ok := secretData[key]
	if !ok {
		return nil, fmt.Errorf("missing %q field in tls secret", key)
	}
	switch typed := value.(type) {
	case string:
		if strings.TrimSpace(typed) == "" {
			return nil, fmt.Errorf("tls secret field %q is empty", key)
		}
		return []byte(typed), nil
	case []byte:
		if len(typed) == 0 {
			return nil, fmt.Errorf("tls secret field %q is empty", key)
		}
		return typed, nil
	default:
		return nil, fmt.Errorf("tls secret field %q must be a string, got %T", key, value)
	}
}

func recordError(span trace.Span, err error) {
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}
