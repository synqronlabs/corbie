// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	vaultapi "github.com/hashicorp/vault/api"

	"corbie.sh/config"

	"uuid"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/jackc/pgx/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/httpcall"
	"corbie.sh/routing/luabox"
	"corbie.sh/routing/policy"
	"corbie.sh/routing/recipientsets"
	secretstore "corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

const (
	instrumentationName = "corbie.sh/routing/runtime"

	// revisionTTL is the publish propagation window: a listener picks up a
	// newly published revision within this time. Revisions themselves are
	// immutable, so the program cache keyed by revision ID never invalidates.
	revisionTTL       = 30 * time.Second
	revisionCacheSize = 4096
	tenantTTL         = 5 * time.Minute
	tenantCacheSize   = 4096
)

// Store is the subset of queries the runtime reads.
type Store interface {
	GetActiveListenerScript(ctx context.Context, listenerID uuid.UUID) (db.GetActiveListenerScriptRow, error)
	GetTenant(ctx context.Context, id uuid.UUID) (db.Tenant, error)
	GetWebhookEndpointByRef(ctx context.Context, arg db.GetWebhookEndpointByRefParams) (db.WebhookEndpoint, error)
}

// EndpointSecrets loads an endpoint's Vault-backed signing secret.
type EndpointSecrets interface {
	GetWebhookEndpoint(ctx context.Context, tenantID uuid.UUID, vaultPath string) (secretstore.WebhookEndpointSecret, error)
	GetWebhookEndpointCredential(ctx context.Context, tenantID uuid.UUID, ref string) (string, error)
}

// Options configures a Runtime.
type Options struct {
	Logger  *slog.Logger
	Engine  *luabox.Engine
	Store   Store
	Secrets EndpointSecrets
	// BlockedCIDRs extends the always-refused non-public ranges for corbie.http.
	BlockedCIDRs []string
	// AllowPrivateDestinations permits non-public endpoint addresses.
	// Development only; config validation rejects it elsewhere.
	AllowPrivateDestinations bool
}

// Runtime evaluates listener routing scripts for a runtime service. It owns
// the revision and tenant caches, the HTTP endpoint client, and the
// observability for every invocation. It is safe for concurrent use.
type Runtime struct {
	logger    *slog.Logger
	store     Store
	evaluator *policy.Evaluator
	http      *httpcall.Client
	revisions *expirable.LRU[uuid.UUID, cachedRevision]
	tenants   *expirable.LRU[uuid.UUID, string]
	metrics   metrics
	tracer    trace.Tracer
}

type cachedRevision struct {
	revision policy.Revision
	ok       bool
}

// New constructs a Runtime.
func New(options Options) (*Runtime, error) {
	if options.Engine == nil || options.Store == nil {
		return nil, errors.New("routing runtime requires a sandbox engine and a store")
	}
	logger := options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	m, err := newMetrics(otel.Meter(instrumentationName))
	if err != nil {
		return nil, fmt.Errorf("routing runtime metrics: %w", err)
	}
	r := &Runtime{
		logger:    logger,
		store:     options.Store,
		evaluator: policy.NewEvaluator(options.Engine),
		revisions: expirable.NewLRU[uuid.UUID, cachedRevision](revisionCacheSize, nil, revisionTTL),
		tenants:   expirable.NewLRU[uuid.UUID, string](tenantCacheSize, nil, tenantTTL),
		metrics:   m,
		tracer:    otel.Tracer(instrumentationName),
	}
	r.http = httpcall.New(httpcall.Options{
		Logger:       logger,
		Resolver:     endpointResolver{store: options.Store, secrets: options.Secrets},
		Metrics:      m,
		Blocked:      options.BlockedCIDRs,
		AllowPrivate: options.AllowPrivateDestinations,
	})
	return r, nil
}

// Listener identifies the listener being evaluated.
type Listener struct {
	ID       uuid.UUID
	TenantID uuid.UUID
}

// Input is one invocation's per-message state.
type Input struct {
	Facts *mailfacts.Facts
	Sets  recipientsets.Source
	// Deadline bounds the invocation by the enclosing routing budget, such as
	// the MTA transaction budget. Zero means only the invocation timeout.
	Deadline time.Time
	// HTTPCache, when set, shares identical corbie.http calls across the
	// transaction's invocations.
	HTTPCache *policy.HTTPCache
}

// TenantSlug returns a tenant's slug for mail.tenant.slug.
func (r *Runtime) TenantSlug(ctx context.Context, tenantID uuid.UUID) (string, error) {
	if slug, ok := r.tenants.Get(tenantID); ok {
		return slug, nil
	}
	tenant, err := r.store.GetTenant(ctx, tenantID)
	if err != nil {
		return "", fmt.Errorf("load tenant %s: %w", tenantID, err)
	}
	r.tenants.Add(tenantID, tenant.Slug)
	return tenant.Slug, nil
}

// revision loads the listener's published revision. ok is false when the
// listener has no published script.
func (r *Runtime) revision(ctx context.Context, listenerID uuid.UUID) (policy.Revision, bool, error) {
	if cached, found := r.revisions.Get(listenerID); found {
		return cached.revision, cached.ok, nil
	}
	row, err := r.store.GetActiveListenerScript(ctx, listenerID)
	if errors.Is(err, pgx.ErrNoRows) {
		r.revisions.Add(listenerID, cachedRevision{})
		return policy.Revision{}, false, nil
	}
	if err != nil {
		return policy.Revision{}, false, fmt.Errorf("load published script for listener %s: %w", listenerID, err)
	}
	var dependencies policy.Dependencies
	if err := json.Unmarshal(row.Dependencies, &dependencies); err != nil {
		return policy.Revision{}, false, fmt.Errorf("%w: decode dependencies of revision %s: %w", policy.ErrDependencyUnresolved, row.ID, err)
	}
	revision := policy.Revision{ID: row.ID, ListenerID: row.ListenerID, Number: row.Revision, Bytecode: row.Bytecode, Dependencies: dependencies}
	r.revisions.Add(listenerID, cachedRevision{revision: revision, ok: true})
	return revision, true, nil
}

// Evaluate runs the listener's published script for one invocation. A
// listener without a published script gets the listener-type default. A
// returned error is an infrastructure fault; the caller answers 451.
func (r *Runtime) Evaluate(ctx context.Context, listener Listener, input Input) (*policy.Outcome, error) {
	ctx, span := r.tracer.Start(ctx, "smtp.routing.script", trace.WithAttributes(
		attribute.String("corbie.tenant_id", listener.TenantID.String()),
		attribute.String("corbie.listener_id", listener.ID.String()),
	))
	defer span.End()

	revision, ok, err := r.revision(ctx, listener.ID)
	if err != nil {
		r.infraFault(ctx, span, listener, err)
		return nil, err
	}
	if !ok {
		outcome := &policy.Outcome{Terminal: policy.DefaultTerminal(input.Facts.ListenerType), DefaultApplied: true}
		span.SetAttributes(attribute.String("script.outcome", "no_script"))
		r.metrics.recordInvocation(ctx, listener, outcome)
		return outcome, nil
	}

	outcome, err := r.evaluator.Evaluate(ctx, revision, policy.Input{
		Facts:     input.Facts,
		Sets:      input.Sets,
		HTTP:      r.http.Caller(listener.TenantID, listener.ID, revision.ID),
		Deadline:  input.Deadline,
		HTTPCache: input.HTTPCache,
	})
	span.SetAttributes(attribute.Int64("script.revision", int64(revision.Number)))
	if err != nil {
		r.infraFault(ctx, span, listener, err)
		return nil, err
	}

	result := "ok"
	if outcome.Fault != nil {
		result = "fault"
		span.SetAttributes(attribute.String("script.error_reason", outcome.Fault.Reason))
		logger := telemetry.LoggerWithTrace(r.logger, ctx)
		if outcome.Fault.Reason == policy.FaultReasonQuarantined {
			logger.Debug("routing script listener is quarantined", "tenant_id", listener.TenantID.String(), "listener_id", listener.ID.String(), "script_revision", revision.Number)
		} else {
			logger.Warn("routing script fault; fault terminal applied",
				"tenant_id", listener.TenantID.String(), "listener_id", listener.ID.String(),
				"script_revision", revision.Number, "reason", outcome.Fault.Reason, "line", outcome.Fault.Line,
				"terminal", string(outcome.Terminal.Kind),
				"message", truncate(outcome.Fault.Message, 200), "will_retry", outcome.Terminal.Kind == policy.KindDefer)
			if r.evaluator.Quarantined(listener.ID, revision.ID) {
				logger.Info("routing script listener quarantined after repeated faults; publish a fixed revision",
					"tenant_id", listener.TenantID.String(), "listener_id", listener.ID.String(), "script_revision", revision.Number)
			}
		}
	}
	for _, line := range outcome.Logs {
		telemetry.LoggerWithTrace(r.logger, ctx).Debug("routing script log", "listener_id", listener.ID.String(), "script_revision", revision.Number, "line", line)
	}
	span.SetAttributes(
		attribute.String("script.outcome", result),
		attribute.String("script.terminal", string(outcome.Terminal.Kind)),
		attribute.Int("script.intents", len(outcome.Intents)),
		attribute.Int("script.http_calls", len(outcome.HTTPCalls)),
		attribute.Float64("script.cpu_ms", float64(outcome.Duration.Microseconds())/1000),
	)
	r.metrics.recordInvocation(ctx, listener, outcome)
	r.metrics.recordQuarantine(ctx, listener, r.evaluator.Quarantined(listener.ID, revision.ID))
	return outcome, nil
}

func (r *Runtime) infraFault(ctx context.Context, span trace.Span, listener Listener, err error) {
	span.RecordError(err)
	span.SetStatus(codes.Error, "routing script infrastructure fault")
	telemetry.LoggerWithTrace(r.logger, ctx).Error("routing script infrastructure fault; deferring message",
		"tenant_id", listener.TenantID.String(), "listener_id", listener.ID.String(), "err", err, "will_retry", true)
	r.metrics.infraFaults.Add(ctx, 1)
}

func truncate(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit]
}

// endpointResolver resolves corbie.http endpoints from the tenant's active
// webhook_endpoints rows and their Vault-backed signing secrets.
type endpointResolver struct {
	store   Store
	secrets EndpointSecrets
}

// ResolveEndpoint implements httpendpoints.Resolver for a tenant's endpoint ref.
func (r endpointResolver) ResolveEndpoint(ctx context.Context, tenantID uuid.UUID, ref string) (httpcall.Endpoint, error) {
	if r.secrets == nil {
		return httpcall.Endpoint{}, httpcall.ErrEndpointUnavailable
	}
	row, err := r.store.GetWebhookEndpointByRef(ctx, db.GetWebhookEndpointByRefParams{TenantID: tenantID, WebhookRef: ref})
	if err != nil {
		return httpcall.Endpoint{}, fmt.Errorf("resolve endpoint %q: %w", ref, err)
	}
	if !row.IsActive {
		return httpcall.Endpoint{}, fmt.Errorf("%w: endpoint %q is inactive", httpcall.ErrEndpointUnavailable, ref)
	}
	secret, err := r.secrets.GetWebhookEndpoint(ctx, tenantID, row.VaultPath)
	if err != nil {
		return httpcall.Endpoint{}, fmt.Errorf("load endpoint %q signing secret: %w", ref, err)
	}
	if strings.TrimSpace(secret.SigningSecret) == "" {
		return httpcall.Endpoint{}, fmt.Errorf("%w: endpoint %q has no signing secret", httpcall.ErrEndpointUnavailable, ref)
	}
	kid := strings.TrimSpace(secret.SigningKID)
	if kid == "" {
		kid = row.SigningKid
	}
	endpoint := httpcall.Endpoint{ID: row.ID, Ref: row.WebhookRef, URL: row.TargetUrl, SigningKID: kid, Secret: secret.SigningSecret}
	if row.CredentialHeader != nil && row.CredentialVaultPath != nil {
		value, err := r.secrets.GetWebhookEndpointCredential(ctx, tenantID, *row.CredentialVaultPath)
		if err != nil {
			return httpcall.Endpoint{}, fmt.Errorf("load endpoint %q credential: %w", ref, err)
		}
		endpoint.CredentialHeader, endpoint.CredentialValue = *row.CredentialHeader, value
	}
	return endpoint, nil
}

// RoutingDecisionProto renders an outcome as the task metadata routing block.
func RoutingDecisionProto(outcome *policy.Outcome, terminal events.TerminalActionType) *events.RoutingDecision {
	decision := &events.RoutingDecision{TerminalAction: terminal}
	if outcome == nil {
		return decision
	}
	decision.UsedListenerDefault = outcome.DefaultApplied
	if outcome.RevisionID != uuid.Nil() {
		id := outcome.RevisionID.String()
		decision.ScriptRevisionId = &id
		decision.ScriptRevision = outcome.Revision
	}
	for _, intent := range outcome.Intents {
		decision.Intents = append(decision.Intents, intentProto(intent))
	}
	for _, skipped := range outcome.Skipped {
		decision.Skipped = append(decision.Skipped, &events.RoutingSkippedIntent{Intent: intentProto(skipped.Intent), Reason: skipped.Reason})
	}
	decision.Log = append(decision.Log, outcome.Logs...)
	if outcome.Fault != nil {
		decision.Fault = &events.RoutingFault{Reason: outcome.Fault.Reason, Message: outcome.Fault.Message, Line: int32(outcome.Fault.Line)} // #nosec G115 -- source line
	}
	for _, call := range outcome.HTTPCalls {
		decision.HttpCalls = append(decision.HttpCalls, &events.RoutingHTTPCall{
			Endpoint: call.Endpoint, Status: int32(call.Status), DurationMs: call.DurationMS, // #nosec G115 -- HTTP status
			TimeoutMs:    call.TimeoutMS,
			RequestBytes: int32(call.RequestBytes), ResponseBytes: int32(call.ResponseBytes), Error: call.Error, // #nosec G115 -- bounded by the 64 KiB caps
			Cached: call.Cached,
		})
	}
	return decision
}

func intentProto(intent policy.Intent) *events.RoutingIntent {
	return &events.RoutingIntent{
		Kind: string(intent.Kind), Header: intent.Header, Value: intent.Value, Address: intent.Address, Ref: intent.Ref,
		Pool: intent.Pool, Key: intent.Key, Template: intent.Template, Code: int32(intent.Code), // #nosec G115 -- validated SMTP code
		Enhanced: intent.Enhanced, Text: intent.Text, Reason: intent.Reason,
	}
}

type metrics struct {
	invocations otelmetric.Int64Counter
	faults      otelmetric.Int64Counter
	infraFaults otelmetric.Int64Counter
	duration    otelmetric.Float64Histogram
	overBudget  otelmetric.Int64Counter
	intents     otelmetric.Int64Counter
	quarantined otelmetric.Int64Gauge
	httpCalls   otelmetric.Int64Counter
	httpTime    otelmetric.Float64Histogram
}

func newMetrics(meter otelmetric.Meter) (metrics, error) {
	var m metrics
	var err error
	if m.invocations, err = meter.Int64Counter("corbie.routing_script.invocations", otelmetric.WithDescription("Routing script invocations by outcome.")); err != nil {
		return m, err
	}
	if m.faults, err = meter.Int64Counter("corbie.routing_script.faults", otelmetric.WithDescription("Routing script faults by reason; MTA defers and submission delivers through the shared pool.")); err != nil {
		return m, err
	}
	if m.infraFaults, err = meter.Int64Counter("corbie.routing_script.infrastructure_faults", otelmetric.WithDescription("Routing script infrastructure faults; the message was deferred.")); err != nil {
		return m, err
	}
	if m.duration, err = meter.Float64Histogram("corbie.routing_script.duration", otelmetric.WithUnit("s"), telemetry.FastDuration(), otelmetric.WithDescription("Routing script invocation duration, endpoint waits included.")); err != nil {
		return m, err
	}
	if m.overBudget, err = meter.Int64Counter("corbie.routing_script.compute_target_exceeded", otelmetric.WithDescription("Invocations above the measured 20 ms compute target.")); err != nil {
		return m, err
	}
	if m.intents, err = meter.Int64Counter("corbie.routing_script.intents", otelmetric.WithDescription("Executed and skipped routing script intents by kind.")); err != nil {
		return m, err
	}
	if m.quarantined, err = meter.Int64Gauge("corbie.routing_script.quarantined", otelmetric.WithDescription("1 while a listener revision is quarantined.")); err != nil {
		return m, err
	}
	if m.httpCalls, err = meter.Int64Counter("corbie.routing_script.http_calls", otelmetric.WithDescription("corbie.http calls by outcome class.")); err != nil {
		return m, err
	}
	if m.httpTime, err = meter.Float64Histogram("corbie.routing_script.http_duration", otelmetric.WithUnit("s"), telemetry.FastDuration(), otelmetric.WithDescription("corbie.http call duration.")); err != nil {
		return m, err
	}
	return m, nil
}

func (m metrics) recordInvocation(ctx context.Context, _ Listener, outcome *policy.Outcome) {
	result := "ok"
	if outcome.Fault != nil {
		result = "fault"
		m.faults.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("reason", outcome.Fault.Reason)))
	}
	attrs := otelmetric.WithAttributes(
		attribute.String("outcome", result),
		attribute.String("terminal", string(outcome.Terminal.Kind)),
		attribute.Bool("default_applied", outcome.DefaultApplied),
	)
	m.invocations.Add(ctx, 1, attrs)
	m.duration.Record(ctx, outcome.Duration.Seconds(), attrs)
	if outcome.Duration > policy.ComputeTarget {
		m.overBudget.Add(ctx, 1)
	}
	for _, intent := range outcome.Intents {
		m.intents.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("kind", string(intent.Kind)), attribute.String("result", "executed")))
	}
	for _, skipped := range outcome.Skipped {
		m.intents.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("kind", string(skipped.Intent.Kind)), attribute.String("result", "skipped")))
	}
}

func (m metrics) recordQuarantine(ctx context.Context, listener Listener, quarantined bool) {
	value := int64(0)
	if quarantined {
		value = 1
	}
	m.quarantined.Record(ctx, value, otelmetric.WithAttributes(attribute.String("listener_id", listener.ID.String())))
}

// RecordCall implements httpendpoints.Metrics.
func (m metrics) RecordCall(ctx context.Context, _, _ uuid.UUID, _ string, outcome string, duration time.Duration) {
	attrs := otelmetric.WithAttributes(attribute.String("outcome", outcome))
	m.httpCalls.Add(ctx, 1, attrs)
	m.httpTime.Record(ctx, duration.Seconds(), attrs)
}

// NewForService builds the sandbox engine and a Runtime for an SMTP service
// binary. The engine is part of the build; a missing or stale guest artifact
// fails startup rather than deferring every message. The returned close
// function releases the engine.
func NewForService(ctx context.Context, logger *slog.Logger, store Store, vault *vaultapi.Client, mountPath string, httpCfg config.ScriptHTTP) (*Runtime, func(), error) {
	engine, err := luabox.NewEngine(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("start routing script sandbox: %w", err)
	}
	closeEngine := func() { _ = engine.Close(context.Background()) }
	var secrets EndpointSecrets
	if vault != nil {
		store, err := secretstore.NewVaultTenantResourceSecretStore(vault, mountPath)
		if err != nil {
			closeEngine()
			return nil, nil, fmt.Errorf("create endpoint secret store: %w", err)
		}
		secrets = store
	}
	runtime, err := New(Options{Logger: logger, Engine: engine, Store: store, Secrets: secrets, BlockedCIDRs: httpCfg.BlockedCIDRs, AllowPrivateDestinations: httpCfg.AllowPrivateDestinations})
	if err != nil {
		closeEngine()
		return nil, nil, err
	}
	return runtime, closeEngine, nil
}
