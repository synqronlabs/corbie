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
	"strconv"
	"sync/atomic"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"corbie.sh/config"
	"corbie.sh/httpguard"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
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
	// openBreakers counts subscriptions paused by their breaker.
	openBreakers *atomic.Int64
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
	openBreakers := &atomic.Int64{}
	m, err := newMetrics(otel.Meter(instrumentationName), openBreakers)
	if err != nil {
		return nil, err
	}
	client := opts.HTTPClient
	if client == nil {
		client = guardedClient(opts.ScriptHTTP)
	}
	return &Service{
		logger: opts.Logger, store: opts.Store, js: opts.Consumers, endpoints: newEndpoints(opts.Secrets),
		http: client, metrics: m, now: time.Now, workers: make(map[uuid.UUID]*worker), openBreakers: openBreakers,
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
	w.breaker.open = s.openBreakers
	w.sub.Store(&row)
	s.workers[row.SubscriptionID] = w
	go w.run(workerCtx)
}

func (w *worker) stop() {
	w.cancel()
	<-w.done
	w.breaker.release()
}

func (s *Service) stopAll() {
	for id, w := range s.workers {
		w.stop()
		delete(s.workers, id)
	}
}

// metrics counts delivery attempts by event kind, outcome, and the endpoint's status class, times
// the requests, and reports how many subscriptions are paused by their breaker.
type metrics struct {
	attempts metric.Int64Counter
	duration metric.Float64Histogram
}

func newMetrics(meter metric.Meter, openBreakers *atomic.Int64) (metrics, error) {
	attempts, err := meter.Int64Counter("corbie.webhooks.delivery_attempts",
		metric.WithDescription("Notification webhook delivery attempts by event kind, outcome, and status class."))
	if err != nil {
		return metrics{}, fmt.Errorf("webhooks: delivery attempts counter: %w", err)
	}
	duration, err := meter.Float64Histogram("corbie.webhooks.request_duration",
		metric.WithDescription("Time for a webhook endpoint to answer a delivery."), metric.WithUnit("s"), telemetry.FastDuration())
	if err != nil {
		return metrics{}, fmt.Errorf("webhooks: request duration histogram: %w", err)
	}
	_, err = meter.Int64ObservableGauge("corbie.webhooks.paused_subscriptions",
		metric.WithDescription("Subscriptions whose endpoint kept failing and whose deliveries are paused."),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(openBreakers.Load())
			return nil
		}))
	if err != nil {
		return metrics{}, fmt.Errorf("webhooks: paused subscriptions gauge: %w", err)
	}
	return metrics{attempts: attempts, duration: duration}, nil
}

// statusClass is the endpoint's answer as a bounded label: 2xx to 5xx, or none when it did not
// answer.
func statusClass(res result) string {
	if res.status < 100 || res.status > 599 {
		return "none"
	}
	return strconv.Itoa(res.status/100) + "xx"
}

func (m metrics) recordDuration(ctx context.Context, kind string, res result, d time.Duration) {
	if m.duration != nil {
		m.duration.Record(ctx, d.Seconds(), metric.WithAttributes(attribute.String("event", kind), attribute.String("status_class", statusClass(res))))
	}
}

func (m metrics) record(ctx context.Context, kind string, res result) {
	outcome := "retried"
	if res.delivered {
		outcome = "delivered"
	}
	m.attempts.Add(ctx, 1, metric.WithAttributes(attribute.String("event", kind), attribute.String("outcome", outcome),
		attribute.String("status_class", statusClass(res))))
}
