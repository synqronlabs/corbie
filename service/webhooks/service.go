// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooks

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"corbie.sh/config"
	"corbie.sh/httpguard"
	db "corbie.sh/store/postgres/gen"
)

const (
	instrumentationName = "corbie.sh/service/webhooks"
	// refreshInterval is how often the set of webhook subscriptions is read, and so how long a new,
	// changed, or deleted subscription takes to start, change, or stop delivery.
	refreshInterval = 15 * time.Second
)

// Store lists the webhook subscriptions with their endpoints. *db.Queries implements it.
type Store interface {
	ListWebhookSubscriptionTargets(ctx context.Context) ([]db.ListWebhookSubscriptionTargetsRow, error)
}

// Consumers opens a durable consumer by name. jetstream.JetStream implements it. The service never
// creates, changes, or deletes a consumer: the control plane owns them.
type Consumers interface {
	Consumer(ctx context.Context, stream, consumer string) (jetstream.Consumer, error)
}

// Options are what a Service is built from. HTTPClient is for tests; without it, requests go
// through a transport that dials only public destinations, as routing-script calls do.
type Options struct {
	Logger     *slog.Logger
	Store      Store
	Secrets    Secrets
	Consumers  Consumers
	ScriptHTTP config.ScriptHTTP
	HTTPClient *http.Client
}

// Service delivers each webhook subscription's events to its endpoint.
type Service struct {
	logger    *slog.Logger
	store     Store
	js        Consumers
	endpoints *endpoints
	http      *http.Client
	metrics   metrics
	now       func() time.Time
	// workers are the running deliveries by subscription. Only Run touches it.
	workers map[uuid.UUID]*worker
}

// New checks the dependencies and returns the Service.
func New(opts Options) (*Service, error) {
	switch {
	case opts.Logger == nil:
		return nil, errors.New("webhooks: logger is required")
	case opts.Store == nil:
		return nil, errors.New("webhooks: store is required")
	case opts.Secrets == nil:
		return nil, errors.New("webhooks: secret store is required")
	case opts.Consumers == nil:
		return nil, errors.New("webhooks: consumers are required")
	}
	m, err := newMetrics(otel.Meter(instrumentationName))
	if err != nil {
		return nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		client = guardedClient(opts.ScriptHTTP)
	}
	return &Service{
		logger: opts.Logger, store: opts.Store, js: opts.Consumers, endpoints: newEndpoints(opts.Secrets),
		http: client, metrics: m, now: time.Now, workers: make(map[uuid.UUID]*worker),
	}, nil
}

// guardedClient dials only public destinations unless the environment allows private ones,
// verifies TLS, and never follows a redirect: a 3xx is a failed delivery.
func guardedClient(cfg config.ScriptHTTP) *http.Client {
	dialer := httpguard.SafeDialer{
		Context:      "notification webhook",
		Blocked:      httpguard.ParseBlockedPrefixes(cfg.BlockedCIDRs),
		AllowPrivate: cfg.AllowPrivateDestinations,
		Resolver:     net.DefaultResolver,
		Dialer:       net.Dialer{Timeout: requestTimeout, KeepAlive: 30 * time.Second},
	}
	return &http.Client{
		Transport: &http.Transport{
			DialContext:         dialer.DialContext,
			ForceAttemptHTTP2:   true,
			MaxIdleConns:        256,
			MaxIdleConnsPerHost: fetchBatch,
			IdleConnTimeout:     90 * time.Second,
			TLSHandshakeTimeout: requestTimeout,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// Run delivers until ctx ends, re-reading the subscriptions every refreshInterval, then stops every
// delivery and waits for it.
func (s *Service) Run(ctx context.Context) error {
	defer s.stopAll()
	ticker := time.NewTicker(refreshInterval)
	defer ticker.Stop()
	for {
		if err := s.reconcile(ctx); err != nil && ctx.Err() == nil {
			s.logger.ErrorContext(ctx, "read webhook subscriptions failed; keeping current deliveries and retrying", "err", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// reconcile starts a worker for each subscription whose endpoint is active, updates the endpoint
// and event types of the ones running, and stops the rest.
func (s *Service) reconcile(ctx context.Context) error {
	rows, err := s.store.ListWebhookSubscriptionTargets(ctx)
	if err != nil {
		return fmt.Errorf("list webhook subscriptions: %w", err)
	}
	wanted := make(map[uuid.UUID]bool, len(rows))
	for _, row := range rows {
		wanted[row.SubscriptionID] = true
		if w, ok := s.workers[row.SubscriptionID]; ok {
			w.sub.Store(&row)
			continue
		}
		s.start(ctx, row)
	}
	for id, w := range s.workers {
		if !wanted[id] {
			w.stop()
			delete(s.workers, id)
		}
	}
	return nil
}

func (s *Service) start(ctx context.Context, row db.ListWebhookSubscriptionTargetsRow) {
	workerCtx, cancel := context.WithCancel(ctx)
	w := &worker{svc: s, subscriptionID: row.SubscriptionID, listenerID: row.ListenerID, cancel: cancel, done: make(chan struct{})}
	w.sub.Store(&row)
	s.workers[row.SubscriptionID] = w
	go w.run(workerCtx)
}

func (w *worker) stop() {
	w.cancel()
	<-w.done
}

func (s *Service) stopAll() {
	for id, w := range s.workers {
		w.stop()
		delete(s.workers, id)
	}
}

// metrics counts delivery attempts by event kind and outcome.
type metrics struct {
	attempts metric.Int64Counter
}

func newMetrics(meter metric.Meter) (metrics, error) {
	attempts, err := meter.Int64Counter("corbie.webhooks.delivery_attempts",
		metric.WithDescription("Notification webhook delivery attempts by event kind and outcome."))
	if err != nil {
		return metrics{}, fmt.Errorf("webhooks: delivery attempts counter: %w", err)
	}
	return metrics{attempts: attempts}, nil
}

func (m metrics) record(ctx context.Context, kind string, res result) {
	outcome := "retried"
	if res.delivered {
		outcome = "delivered"
	}
	m.attempts.Add(ctx, 1, metric.WithAttributes(attribute.String("event", kind), attribute.String("outcome", outcome)))
}
