// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"corbie.sh/accept"
	routingruntime "corbie.sh/routing/runtime"

	"uuid"

	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"
	"github.com/synqronlabs/raven/spf"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/mail/mailaddr"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/mail/srs"
	mailnotify "corbie.sh/notify"
	generatedoutbox "corbie.sh/outbox"
	mailpolicy "corbie.sh/routing/policy"
	"corbie.sh/routing/recipientsets"
	"corbie.sh/rspamd"
	"corbie.sh/scratchfs"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
	"corbie.sh/tlsreload"
)

const (
	instrumentationName         = "corbie.sh/service/mta"
	deliveryByMinSeconds        = 300
	metricActiveSessions        = "corbie.smtp_mta.active_sessions"
	metricCommandTotal          = "corbie.smtp_mta.commands"
	metricCommandDuration       = "corbie.smtp_mta.command_duration"
	metricAcceptedMessages      = "corbie.smtp_mta.accepted_messages"
	metricAcceptedMsgSize       = "corbie.smtp_mta.accepted_message_size"
	metricRecipientCount        = "corbie.smtp_mta.recipient_count"
	metricContextCount          = "corbie.smtp_mta.context_count"
	metricEgressTasks           = "corbie.smtp_mta.egress_tasks"
	metricContextOutcomes       = "corbie.smtp_mta.routing_context_outcomes"
	metricRspamdScans           = "corbie.smtp_mta.rspamd_scans"
	metricAutoReplySuppressions = "corbie.smtp_mta.auto_reply_suppressions"
)

var errFeedbackReportTooLarge = errors.New("feedback report too large")

type inboundRouteResolver interface {
	GetInboundRouteByDomain(ctx context.Context, domainName string) (db.InboundRoute, error)
	GetListener(ctx context.Context, id uuid.UUID) (db.Listener, error)
	ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error)
	GetAutoReplyTemplateByRef(ctx context.Context, arg db.GetAutoReplyTemplateByRefParams) (db.AutoReplyTemplate, error)
	GetDomainByName(ctx context.Context, arg db.GetDomainByNameParams) (db.Domain, error)
	GetFeedbackDeliveryRefByTokenHash(ctx context.Context, tokenHash []byte) (db.FeedbackDeliveryRef, error)
	GetForwardingSRSRefByTokenHash(ctx context.Context, tokenHash []byte) (db.ForwardingSrsRef, error)
	UpsertMTARecipientOutcome(ctx context.Context, arg db.UpsertMTARecipientOutcomeParams) (db.MtaRecipientOutcome, error)
	InsertSRSReturnReceiptAndOutbox(ctx context.Context, arg db.InsertSRSReturnReceiptAndOutboxParams) (bool, error)
	ClaimNextGeneratedTaskOutbox(ctx context.Context, arg db.ClaimNextGeneratedTaskOutboxParams) (db.SmtpGeneratedTaskOutbox, error)
	CompleteGeneratedTaskOutbox(ctx context.Context, arg db.CompleteGeneratedTaskOutboxParams) (int64, error)
	RetryGeneratedTaskOutbox(ctx context.Context, arg db.RetryGeneratedTaskOutboxParams) (int64, error)
	DeleteFinishedGeneratedTaskOutbox(ctx context.Context, arg db.DeleteFinishedGeneratedTaskOutboxParams) (int64, error)
	GeneratedTaskOutboxBacklog(ctx context.Context, ownerService string) (db.GeneratedTaskOutboxBacklogRow, error)
	GetTenantFeature(ctx context.Context, arg db.GetTenantFeatureParams) (bool, error)
}

type smtpForwardDestinationResolver interface {
	GetVerifiedSMTPForwardDestinationByRef(context.Context, db.GetVerifiedSMTPForwardDestinationByRefParams) (db.SmtpForwardDestination, error)
}

// Service hosts the Raven-backed SMTP MTA listener.
type Service struct {
	logger           *slog.Logger
	server           *ravenserver.Server
	addr             string
	domain           string
	rateLimiter      admissionLimiter
	rateLimitChecker func(context.Context) error
	tlsReloader      *tlsreload.Reloader
	outbox           *generatedoutbox.Dispatcher
}

// Acceptance is what mta accepts messages with: the accept path's resolved settings, secrets
// included, and the Acceptor built from them.
type Acceptance struct {
	Config   config.Accept
	Acceptor *accept.Acceptor
}

// Options are what New needs to run the MTA listener.
type Options struct {
	Logger    *slog.Logger
	Bootstrap *config.Bootstrap
	Secrets   config.SecretProvider
	Queries   db.Querier
	Publisher messaging.Publisher
	Listener  config.SMTPMTA
	// Acceptance is required.
	Acceptance Acceptance
	Rspamd     config.Rspamd
	Feedback   config.SMTPFeedback
	// Scripts evaluates listener routing scripts; without it every normal recipient defers with 451.
	Scripts       *routingruntime.Runtime
	Notifications mailnotify.ProducerOptions
}

func (o Options) validate() error {
	switch {
	case o.Bootstrap == nil:
		return fmt.Errorf("smtp mta: bootstrap config is nil")
	case o.Secrets == nil:
		return fmt.Errorf("smtp mta: secret provider is nil")
	case o.Queries == nil:
		return fmt.Errorf("smtp mta: database queries are nil")
	case o.Publisher == nil:
		return fmt.Errorf("smtp mta: egress publisher is nil")
	case o.Acceptance.Acceptor == nil:
		return fmt.Errorf("smtp mta: acceptor is nil")
	}
	return nil
}

// New constructs the STARTTLS-enabled inbound MTA service.
func New(ctx context.Context, opts Options) (*Service, error) {
	if err := opts.validate(); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("component", "smtp_mta")
	resolvedListenerCfg, err := config.ResolveSMTPMTA(opts.Listener)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: listener config: %w", err)
	}

	tracer := otel.Tracer(instrumentationName)
	tlsReloader, err := newTLSReloader(ctx, opts.Secrets, resolvedListenerCfg, logger, tracer)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: tls config: %w", err)
	}
	acceptCfg, err := config.ResolveAccept(opts.Acceptance.Config)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: accept config: %w", err)
	}
	scanner, err := newScannerFromConfig(opts.Rspamd)
	if err != nil {
		return nil, err
	}
	admission, err := newAdmission(ctx, opts.Queries, resolvedListenerCfg.RateLimits)
	if err != nil {
		return nil, err
	}
	forwardingSRS, err := newForwardingSRSValidator(acceptCfg.PlatformSigning)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: forwarding SRS: %w", err)
	}
	if forwardingSRS == nil {
		return nil, fmt.Errorf("smtp mta: forwarding SRS is not configured")
	}
	service, err := newService(
		serviceParts{
			logger:      logger,
			listenerCfg: resolvedListenerCfg,
			tlsConfig:   tlsReloader.TLSConfig(),
			scratchDir:  acceptCfg.Scratch.Dir,
			routes:      newCachedInboundRouteResolver(opts.Queries),
			pub:         opts.Publisher,
			tracer:      tracer,
			verdicts:    scanner,
			feedbackCfg: config.ResolveSMTPFeedbackIngress(opts.Feedback),
		},
		admission,
		withForwardingSRS(forwardingSRS, acceptCfg.PlatformSigning.Domain),
		withAcceptor(opts.Acceptance.Acceptor),
		withCapacity(acceptCfg.MaxSessions, acceptCfg.Scratch.MaxBytes),
		withNotifications(opts.Notifications),
		withScripts(opts.Scripts),
	)
	if err != nil {
		return nil, err
	}
	service.tlsReloader = tlsReloader
	tlsReloader.Start(ctx)
	return service, nil
}

// newTLSReloader loads the listener's certificate from its secret and keeps it current.
func newTLSReloader(ctx context.Context, secretProvider config.SecretProvider, listenerCfg config.SMTPMTA, logger *slog.Logger, tracer trace.Tracer) (*tlsreload.Reloader, error) {
	return tlsreload.New(ctx, tlsreload.Options{
		Hostname:        listenerCfg.Domain,
		RefreshInterval: time.Duration(listenerCfg.TLS.RefreshIntervalSeconds) * time.Second,
		LoadSecret: func(ctx context.Context) (map[string]any, error) {
			secretData, err := config.ReadTLSSecret(ctx, secretProvider, "smtp-mta", listenerCfg.TLS.SecretPath)
			if err != nil {
				return nil, fmt.Errorf("read tls secret %q: %w", listenerCfg.TLS.SecretPath, err)
			}
			return secretData, nil
		},
		Logger: logger.With("component", "tls_certificate"),
		Tracer: tracer,
	})
}

// newScannerFromConfig returns the Rspamd verdict scanner, or nil when scanning is off.
func newScannerFromConfig(rspamdCfg config.Rspamd) (verdictScanner, error) {
	rspamdCfg, err := config.ResolveRspamd(rspamdCfg)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: rspamd config: %w", err)
	}
	if !rspamdCfg.Enabled {
		return nil, nil
	}
	client, err := rspamd.New(rspamd.Config{
		Addr:           rspamdCfg.Addr,
		ControllerAddr: rspamdCfg.ControllerAddr,
		Timeout:        time.Duration(rspamdCfg.TimeoutSeconds) * time.Second,
		TLSCAFile:      rspamdCfg.TLSCAFile,
	})
	if err != nil {
		return nil, fmt.Errorf("smtp mta: rspamd client: %w", err)
	}
	return newVerdictScanner(client), nil
}

// newAdmission returns the option that applies the configured rate limits, with policies read
// from the database.
func newAdmission(ctx context.Context, queries db.Querier, rateLimits config.SMTPMTARateLimits) (serviceOption, error) {
	rateLimiter, err := newAdmissionLimiterFromConfig(ctx, rateLimits)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: rate limiter: %w", err)
	}
	policyResolver := newDBMTARateLimitPolicyResolver(
		queries,
		rateLimits.DefaultPolicy,
		time.Duration(rateLimits.PolicyCacheTTLSeconds)*time.Second,
	)
	return withRateLimits(rateLimiter, policyResolver, rateLimits), nil
}

type serviceOption func(*serviceOptions)

type serviceOptions struct {
	notifications    mailnotify.ProducerOptions
	rateLimiter      admissionLimiter
	policies         mtaRateLimitPolicyResolver
	rateLimitCfg     config.SMTPMTARateLimits
	forwardingSRS    *srs.Rewriter
	forwardingDomain string
	scripts          scriptRouter
	auth             authenticationVerifier
	acceptor         messageAcceptor
	capacity         *accept.Capacity
}

// withCapacity caps the pod's sessions and scratch bytes.
func withCapacity(maxSessions int, maxScratchBytes int64) serviceOption {
	return func(opts *serviceOptions) {
		opts.capacity = accept.NewCapacity(maxSessions, maxScratchBytes)
	}
}

// withAcceptor sets the accept path every accepted message goes through.
func withAcceptor(acceptor messageAcceptor) serviceOption {
	return func(opts *serviceOptions) {
		opts.acceptor = acceptor
	}
}

// withScripts sets the routing script evaluator. A nil runtime leaves it unset
// so the DATA path defers instead of calling a nil evaluator.
func withScripts(runtime *routingruntime.Runtime) serviceOption {
	return func(opts *serviceOptions) {
		if runtime != nil {
			opts.scripts = runtime
		}
	}
}

// withAuthenticationVerifier replaces the DNS-backed SPF, DKIM, ARC, and DMARC verifier, so a
// test can run the listener without network lookups.
func withAuthenticationVerifier(verifier authenticationVerifier) serviceOption {
	return func(opts *serviceOptions) {
		opts.auth = verifier
	}
}

func withNotifications(options mailnotify.ProducerOptions) serviceOption {
	return func(opts *serviceOptions) { opts.notifications = options }
}

func withForwardingSRS(rewriter *srs.Rewriter, domain string) serviceOption {
	return func(opts *serviceOptions) {
		opts.forwardingSRS = rewriter
		opts.forwardingDomain = strings.ToLower(strings.Trim(strings.TrimSpace(domain), "."))
	}
}

func withRateLimits(limiter admissionLimiter, policies mtaRateLimitPolicyResolver, cfg config.SMTPMTARateLimits) serviceOption {
	return func(opts *serviceOptions) {
		opts.rateLimiter = limiter
		opts.policies = policies
		opts.rateLimitCfg = cfg
	}
}

func tenantSuspensionStoreFromRoutes(routes inboundRouteResolver) tenantSuspensionStore {
	state, _ := routes.(tenantSuspensionStore)
	return state
}

// serviceParts are newService's required parts; tracer and verdicts may be nil.
type serviceParts struct {
	logger      *slog.Logger
	listenerCfg config.SMTPMTA
	tlsConfig   *tls.Config
	scratchDir  string
	routes      inboundRouteResolver
	pub         messaging.Publisher
	tracer      trace.Tracer
	verdicts    verdictScanner
	feedbackCfg config.SMTPFeedback
}

func (p serviceParts) validate() error {
	switch {
	case p.routes == nil:
		return fmt.Errorf("smtp mta: inbound route resolver is nil")
	case p.pub == nil:
		return fmt.Errorf("smtp mta: egress publisher is nil")
	case p.tlsConfig == nil:
		return fmt.Errorf("smtp mta: tls config is nil")
	}
	return nil
}

func newService(p serviceParts, opts ...serviceOption) (*Service, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	if p.logger == nil {
		p.logger = slog.Default()
	}
	if p.tracer == nil {
		p.tracer = otel.Tracer(instrumentationName)
	}

	resolvedScratchDir, err := ensureScratchRoot(p.scratchDir)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: scratch directory: %w", err)
	}

	resolvedCfg, err := config.ResolveSMTPMTA(p.listenerCfg)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: listener config: %w", err)
	}
	serviceOpts := serviceOptions{}
	for _, opt := range opts {
		if opt != nil {
			opt(&serviceOpts)
		}
	}

	metrics, err := newMetrics(otel.Meter(instrumentationName))
	if err != nil {
		return nil, fmt.Errorf("smtp mta: metrics: %w", err)
	}
	auth := serviceOpts.auth
	if auth == nil {
		auth = newAuthenticationVerifier(nil)
	}

	srv := ravenserver.NewServer(&backend{
		logger:           p.logger,
		tracer:           p.tracer,
		metrics:          metrics,
		domain:           resolvedCfg.Domain,
		scratchDir:       resolvedScratchDir,
		routes:           p.routes,
		publisher:        p.pub,
		evaluator:        serviceOpts.scripts,
		auth:             auth,
		tenantState:      tenantSuspensionStoreFromRoutes(p.routes),
		verdicts:         p.verdicts,
		feedback:         config.ResolveSMTPFeedbackIngress(p.feedbackCfg),
		limits:           serviceOpts.rateLimiter,
		policies:         serviceOpts.policies,
		limitCfg:         serviceOpts.rateLimitCfg,
		forwardingSRS:    serviceOpts.forwardingSRS,
		forwardingDomain: serviceOpts.forwardingDomain,
		acceptor:         serviceOpts.acceptor,
		capacity:         serviceOpts.capacity,
		notifications:    serviceOpts.notifications,
		faultReports:     newFaultReporter(),
	}, smtpServerConfig(resolvedCfg, p.tlsConfig, p.logger))

	return &Service{
		logger:      p.logger,
		server:      srv,
		addr:        resolvedCfg.Addr,
		domain:      resolvedCfg.Domain,
		rateLimiter: serviceOpts.rateLimiter,
		outbox:      &generatedoutbox.Dispatcher{Owner: "smtp-mta", Store: p.routes, Publisher: p.pub, Logger: p.logger},
		rateLimitChecker: func(ctx context.Context) error {
			if serviceOpts.rateLimiter == nil {
				return nil
			}
			return serviceOpts.rateLimiter.Ping(ctx)
		},
	}, nil
}

func smtpServerConfig(cfg config.SMTPMTA, tlsConfig *tls.Config, logger *slog.Logger) ravenserver.ServerConfig {
	return ravenserver.ServerConfig{
		Domain:               cfg.Domain,
		Addr:                 cfg.Addr,
		TLSConfig:            tlsConfig,
		MaxMessageBytes:      cfg.RateLimits.MaxMessageBytes,
		EnableSMTPUTF8:       true,
		EnableREQUIRETLS:     true,
		EnableDELIVERBY:      true,
		DeliveryByMinSeconds: deliveryByMinSeconds,
		EnableDSN:            true,
		EnableCHUNKING:       true,
		EnableBINARYMIME:     true,
		ErrorLog:             ravenLogger{logger: logger},
	}
}

// ListenAndServe blocks until the listener exits or ctx is cancelled.
func (s *Service) ListenAndServe(ctx context.Context) error {
	s.logger.Info("starting smtp mta listener", "addr", s.addr, "domain", s.domain)
	if s.outbox != nil {
		go s.outbox.Run(ctx)
	}
	if err := s.server.ListenAndServe(ctx); err != nil {
		return fmt.Errorf("listen and serve: %w", err)
	}
	return nil
}

// RateLimitReadinessCheck verifies the rate-limit backend for readiness. An
// unconfigured service reports ready.
func (s *Service) RateLimitReadinessCheck(ctx context.Context) error {
	if s == nil || s.rateLimitChecker == nil {
		return nil
	}
	return s.rateLimitChecker(ctx)
}

// Close releases the MTA service's TLS reloader and rate limiter resources.
// It is safe on a nil or partially constructed service.
func (s *Service) Close() error {
	if s != nil && s.tlsReloader != nil {
		s.tlsReloader.Close()
	}
	if s != nil && s.rateLimiter != nil {
		s.rateLimiter.Close()
	}
	return nil
}

type backend struct {
	logger           *slog.Logger
	tracer           trace.Tracer
	metrics          metrics
	domain           string
	scratchDir       string
	routes           inboundRouteResolver
	publisher        messaging.Publisher
	evaluator        scriptRouter
	auth             authenticationVerifier
	tenantState      tenantSuspensionStore
	verdicts         verdictScanner
	feedback         config.SMTPFeedback
	limits           admissionLimiter
	policies         mtaRateLimitPolicyResolver
	limitCfg         config.SMTPMTARateLimits
	forwardingSRS    *srs.Rewriter
	forwardingDomain string
	acceptor         messageAcceptor
	capacity         *accept.Capacity
	notifications    mailnotify.ProducerOptions
	faultReports     *faultReporter
}

// NewSession implements the NewSession control-plane operation for the calling tenant.
func (b *backend) NewSession(conn *ravenserver.Conn) (ravenserver.Session, error) {
	sessionID := uuid.New().String()
	logger := b.logger.With(
		"session_id", sessionID,
		"remote_ip", telemetry.HostFromAddr(remoteAddr(conn)),
		"local_ip", telemetry.HostFromAddr(localAddr(conn)),
	)
	ctx, span := b.tracer.Start(conn.Context(), "smtp.mta.session", trace.WithAttributes(
		attribute.String("corbie.smtp.session_id", sessionID),
		attribute.String("corbie.smtp.remote_addr", remoteAddr(conn)),
		attribute.String("corbie.smtp.local_addr", localAddr(conn)),
		attribute.Bool("corbie.smtp.tls_active", conn.TLS() != nil),
	))
	if err := admitSession(b.capacity); err != nil {
		recordSpanError(span, err)
		span.End()
		return nil, err
	}
	sessionLimitReservation, err := b.reserveSession(ctx, telemetry.HostFromAddr(remoteAddr(conn)))
	if err != nil {
		b.capacity.Leave()
		recordSpanError(span, err)
		logRateLimitError(ctx, logger, "CONNECT", err)
		span.End()
		return nil, smtpRateLimitSessionError(err)
	}
	telemetry.LoggerWithTrace(logger, ctx).Debug("smtp mta session initialized", "tls_active", conn.TLS() != nil, "tls_version", tlsVersion(conn))
	b.metrics.addActiveSession(ctx, 1)

	return &session{
		logger:           logger,
		tracer:           b.tracer,
		ctx:              ctx,
		span:             span,
		sessionID:        sessionID,
		metrics:          b.metrics,
		domain:           b.domain,
		scratchDir:       b.scratchDir,
		conn:             conn,
		routes:           b.routes,
		publisher:        b.publisher,
		evaluator:        b.evaluator,
		auth:             b.auth,
		tenantState:      b.tenantState,
		verdicts:         b.verdicts,
		feedback:         b.feedback,
		limits:           b.limits,
		policies:         b.policies,
		limitCfg:         b.limitCfg,
		forwardingSRS:    b.forwardingSRS,
		forwardingDomain: b.forwardingDomain,
		acceptor:         b.acceptor,
		capacity:         b.capacity,
		notifications:    b.notifications,
		faultReports:     b.faultReports,
		bodyType:         ravenserver.Body7Bit,
		rateLimitReservations: []rateLimitReservation{
			sessionLimitReservation,
		},
	}, nil
}

func (b *backend) reserveSession(ctx context.Context, sourceIP string) (rateLimitReservation, error) {
	if b.limits == nil || !b.limitCfg.Enabled {
		return noopRateLimitReservation{}, nil
	}
	return b.limits.Reserve(ctx, []rateLimitBucket{
		sourceRateLimitBucket(b.limitCfg, sourceIP, "session", 1),
		{
			Key:             "mta:global:sessions",
			MaxConcurrency:  b.limitCfg.MaxConcurrentSessions,
			ConcurrencyCost: 1,
		},
	})
}

type acceptedRecipient struct {
	address       string
	options       ravenserver.RcptOptions
	route         db.InboundRoute
	feedback      bool
	feedbackToken string
	srsReturn     *db.ForwardingSrsRef
}

type session struct {
	logger *slog.Logger
	tracer trace.Tracer
	//nolint:containedctx // Session-scoped context spanning the SMTP connection.
	ctx        context.Context
	span       trace.Span
	sessionID  string
	metrics    metrics
	domain     string
	scratchDir string
	conn       *ravenserver.Conn
	routes     inboundRouteResolver
	publisher  messaging.Publisher
	evaluator  scriptRouter
	auth       authenticationVerifier
	// spf is the transaction's SPF check, started at its first routed
	// recipient so the DNS lookups overlap the rest of RCPT and the body.
	spf                   *spfPrefetch
	tenantState           tenantSuspensionStore
	verdicts              verdictScanner
	feedback              config.SMTPFeedback
	bodyType              ravenserver.BodyType
	requiresUTF8          bool
	requireTLS            bool
	deliveryBy            *ravenserver.DeliveryBy
	dsnReturn             ravenserver.DSNReturn
	dsnEnvelopeID         string
	mailFrom              string
	acceptedRecipients    []acceptedRecipient
	acceptedMessages      int
	transactionRef        string
	dataSuccessResponse   string
	limits                admissionLimiter
	policies              mtaRateLimitPolicyResolver
	limitCfg              config.SMTPMTARateLimits
	forwardingSRS         *srs.Rewriter
	forwardingDomain      string
	acceptor              messageAcceptor
	capacity              *accept.Capacity
	notifications         mailnotify.ProducerOptions
	faultReports          *faultReporter
	rateLimitReservations []rateLimitReservation
}

var _ ravenserver.DataSuccessResponseProvider = (*session)(nil)

func (s *session) scratchRoot() string {
	return s.scratchDir
}

func (s *session) hasFeedbackRecipients() bool {
	for _, recipient := range s.acceptedRecipients {
		if recipient.feedback {
			return true
		}
	}
	return false
}

func (s *session) hasNormalRecipients() bool {
	for _, recipient := range s.acceptedRecipients {
		if !recipient.feedback && recipient.srsReturn == nil {
			return true
		}
	}
	return false
}

func (s *session) hasSRSReturnRecipients() bool {
	for _, recipient := range s.acceptedRecipients {
		if recipient.srsReturn != nil {
			return true
		}
	}
	return false
}

func (s *session) isConfiguredFeedbackRecipient(local, domain string) bool {
	domain = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(domain)), ".")
	if domain == "" {
		return false
	}
	foundDomain := false
	for _, configured := range s.feedback.ReportDomains {
		if strings.EqualFold(configured, domain) {
			foundDomain = true
			break
		}
	}
	if !foundDomain {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(local)) {
	case "abuse", "fbl", "feedback", "postmaster":
		return true
	default:
		return false
	}
}

func matchesFeedbackDeliveryAddress(presented, expected string) bool {
	presentedAddress, err := mailaddr.ParseEnvelope(presented)
	if err != nil {
		return false
	}
	expectedAddress, err := mailaddr.ParseEnvelope(expected)
	if err != nil {
		return false
	}
	return presentedAddress.LocalPart == expectedAddress.LocalPart &&
		strings.EqualFold(
			strings.TrimSuffix(strings.TrimSpace(presentedAddress.Domain), "."),
			strings.TrimSuffix(strings.TrimSpace(expectedAddress.Domain), "."),
		)
}

// Mail implements the Mail control-plane operation for the calling tenant.
func (s *session) Mail(from string, opts *ravenserver.MailOptions) (resultErr error) {
	ctx, span := s.startSpan("smtp.mta.mail", telemetry.MailboxSpanAttributes("corbie.smtp.mail_from", from)...)
	commandStartedAt := time.Now()
	commandReason := ""
	defer func() {
		s.finishCommand(ctx, span, "MAIL", commandStartedAt, resultErr, commandReason)
	}()

	s.stopSPFPrefetch()
	s.mailFrom = from
	s.acceptedRecipients = nil
	s.bodyType = ravenserver.Body7Bit
	s.requiresUTF8 = false
	s.requireTLS = false
	s.deliveryBy = nil
	s.dsnReturn = ""
	s.dsnEnvelopeID = ""
	if opts != nil {
		s.bodyType = opts.Body
		s.requiresUTF8 = opts.UTF8
		s.requireTLS = opts.RequireTLS
		s.deliveryBy = opts.DeliveryBy
		s.dsnReturn = opts.Return
		s.dsnEnvelopeID = opts.EnvelopeID
	}

	telemetry.LoggerWithTrace(s.logger, ctx).Debug(
		"smtp mail from accepted",
		"mail_from_domain", telemetry.MailboxDomain(from),
		"body_type", s.bodyType,
		"requires_utf8", s.requiresUTF8,
		"require_tls", s.requireTLS,
	)
	return nil
}

// Rcpt implements the Rcpt control-plane operation for the calling tenant.
func (s *session) Rcpt(to string, opts *ravenserver.RcptOptions) (resultErr error) {
	ctx, span := s.startSpan("smtp.mta.rcpt", telemetry.MailboxSpanAttributes("corbie.smtp.recipient", to)...)
	commandStartedAt := time.Now()
	commandReason := ""
	defer func() {
		s.finishCommand(ctx, span, "RCPT", commandStartedAt, resultErr, commandReason)
	}()

	if err := s.applyRateLimit(ctx, []rateLimitBucket{sourceRateLimitBucket(s.limitCfg, s.sourceIP(), "rcpt", 0)}); err != nil {
		commandReason, resultErr = s.rcptRateLimitRejection(ctx, span, "rate_limited", err)
		return resultErr
	}

	parsedRecipient, err := mailaddr.ParseEnvelope(to)
	if err != nil {
		commandReason, resultErr = s.rejectInvalidRecipient(ctx, span, to, err)
		return resultErr
	}
	routeDomain := strings.ToLower(strings.TrimSpace(parsedRecipient.Domain))

	reason, handled, err := s.acceptSRSReturn(ctx, span, to, routeDomain, opts)
	if handled {
		commandReason, resultErr = reason, err
		return resultErr
	}
	if s.hasSRSReturnRecipients() {
		commandReason = "mixed_srs_return_recipients"
		return &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "SRS return recipients cannot be mixed with other recipients"}
	}

	reason, handled, err = s.acceptFeedback(ctx, span, to, parsedRecipient.LocalPart, routeDomain, opts)
	if handled {
		commandReason, resultErr = reason, err
		return resultErr
	}
	if s.hasFeedbackRecipients() {
		commandReason = "mixed_feedback_recipients"
		return &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "feedback recipients cannot be mixed with normal recipients"}
	}

	commandReason, resultErr = s.acceptRoutedRecipient(ctx, span, to, routeDomain, opts)
	return resultErr
}

// Data implements the Data control-plane operation for the calling tenant.
func (s *session) Data(headers ravenserver.MessageHeaders, body io.Reader) (resultErr error) {
	d, ctx := s.newDataRun(int64(len(headers)))
	defer d.finish(ctx, &resultErr)
	defer d.releaseReservations()

	if err := d.admit(ctx); err != nil {
		return err
	}
	if err := d.readAndSpool(headers, body); err != nil {
		return err
	}
	defer os.Remove(d.bodyPath) //nolint:errcheck
	defer s.capacity.FreeScratch(d.bodyBytes)
	defer os.Remove(d.messagePath) //nolint:errcheck
	defer s.capacity.FreeScratch(d.headerBytes + d.bodyBytes)
	defer d.copies.remove()

	if done, err := d.handleFeedback(ctx); done || err != nil {
		return err
	}
	if err := d.scanAndVerify(ctx); err != nil {
		return err
	}
	if d.scans != nil {
		defer d.scans.stop()
	}
	d.authenticate()
	if done, err := d.handleSRSReturns(ctx); done || err != nil {
		return err
	}
	if err := d.resolveContexts(ctx); err != nil {
		return err
	}
	if err := d.prepareTasks(ctx); err != nil {
		return err
	}
	if err := d.publishTasks(ctx); err != nil {
		return err
	}
	return d.recordAcceptance(ctx)
}

func (s *session) dataFailureLogFields(reason string, cause error, headerBytes, bodyBytes int64, bodyBytesKnown bool) []any {
	fields := []any{
		"reason", reason,
		"err", cause,
		"recipient_count", len(s.acceptedRecipients),
		"header_bytes", headerBytes,
	}
	if bodyBytesKnown {
		fields = append(fields, "body_bytes", bodyBytes)
	}
	if len(s.acceptedRecipients) == 1 {
		recipient := s.acceptedRecipients[0]
		fields = append(fields,
			"recipient_hash", telemetry.HashLogValue(recipient.address),
			"recipient_domain", telemetry.MailboxDomain(recipient.address),
		)
	}
	var tenantID, listenerID uuid.UUID
	for i, recipient := range s.acceptedRecipients {
		recipientTenantID := recipient.route.TenantID
		recipientListenerID := recipient.route.MtaListenerID
		if recipient.srsReturn != nil {
			recipientTenantID = recipient.srsReturn.TenantID
			recipientListenerID = recipient.srsReturn.ListenerID
		}
		if i == 0 {
			tenantID, listenerID = recipientTenantID, recipientListenerID
			continue
		}
		if tenantID != recipientTenantID {
			tenantID = uuid.Nil()
		}
		if listenerID != recipientListenerID {
			listenerID = uuid.Nil()
		}
	}
	if tenantID != uuid.Nil() {
		fields = append(fields, "tenant_id", tenantID.String())
	}
	if listenerID != uuid.Nil() {
		fields = append(fields, "listener_id", listenerID.String())
	}
	return fields
}

func mtaRecipientFailureFields(recipient recipientContext, fields ...any) []any {
	return append(fields,
		"failing_listener_id", recipient.listener.ID.String(),
		"failing_recipient_hash", telemetry.HashLogValue(recipient.recipient.address),
		"failing_recipient_domain", telemetry.MailboxDomain(recipient.recipient.address),
	)
}

// DataSuccessResponse implements the DataSuccessResponse control-plane operation for the calling tenant.
func (s *session) DataSuccessResponse() string {
	return s.dataSuccessResponse
}

func (s *session) publishAcceptanceNotifications(ctx context.Context, inputs []mtaTaskInput, acceptedAt time.Time) {
	if s.notifications.Builder == nil || s.notifications.Publisher == nil {
		return
	}
	for _, input := range inputs {
		task, scratchPath, err := buildAcceptedMessage(input)
		if err != nil {
			s.logger.WarnContext(ctx, "failed to build MTA acceptance notification", "err", err)
			continue
		}
		headers, err := input.copies.headers(scratchPath)
		if err != nil {
			s.logger.WarnContext(ctx, "failed to read MTA acceptance notification headers", "err", err)
			continue
		}
		body, err := s.notifications.Builder.BuildStoredAcceptancePayload(task, headers, 1, acceptedAt, true)
		if err != nil {
			s.logger.WarnContext(ctx, "failed to encode MTA acceptance notification", "err", err)
			continue
		}
		metadata := task.GetMetadata()
		if err := s.notifications.Publisher.Publish(ctx, metadata.GetTenantId(), metadata.GetListenerId(), mailnotify.KindAccepted, metadata.GetTaskId(), body); err != nil {
			s.logger.WarnContext(ctx, "failed to publish MTA acceptance notification", "err", err)
		}
	}
}

func (s *session) publishRawFeedbackReport(ctx context.Context, messagePath string, sizeBytes int64, acceptedAt time.Time, reportID string) error {
	if s.publisher == nil {
		return fmt.Errorf("smtp mta feedback publisher is nil")
	}
	if maxBytes := s.feedback.MaxReportBytes; maxBytes > 0 && sizeBytes > maxBytes {
		return fmt.Errorf("%w: size %d exceeds max %d", errFeedbackReportTooLarge, sizeBytes, maxBytes)
	}
	raw, err := scratchfs.ReadFile(s.scratchRoot(), messagePath)
	if err != nil {
		return fmt.Errorf("read feedback report spool: %w", err)
	}
	if maxBytes := s.feedback.MaxReportBytes; maxBytes > 0 && int64(len(raw)) > maxBytes {
		return fmt.Errorf("%w: size %d exceeds max %d", errFeedbackReportTooLarge, len(raw), maxBytes)
	}
	rcpts := make([]string, 0, len(s.acceptedRecipients))
	for _, recipient := range s.acceptedRecipients {
		rcpts = append(rcpts, recipient.address)
	}
	report := &events.RawFeedbackReport{
		ReportId:         reportID,
		ReceivedAtUnixMs: acceptedAt.UTC().UnixMilli(),
		Source:           "smtp-mta",
		PeerIp:           telemetry.HostFromAddr(remoteAddr(s.conn)),
		MailFrom:         s.mailFrom,
		RcptTo:           rcpts,
		RawRfc822:        raw,
		SizeBytes:        int64(len(raw)),
	}
	return s.publisher.Publish(ctx, s.feedback.RawSubject, report, messaging.WithMessageID(reportID))
}

type recipientContext struct {
	recipient acceptedRecipient
	listener  db.Listener
	decision  routingDecision
	verdicts  *events.MtaVerdicts
	// rspamdScanned reports that the listener's message scan counts a usage
	// unit.
	rspamdScanned bool
}

// messageFacts carries the accepted message's identity and sizes into the
// per-recipient routing facts.
type messageFacts struct {
	ref         string
	headerBytes int64
	bodyBytes   int64
	has8Bit     bool
	receivedAt  time.Time
	bodyPath    string
	// content is the message's decoded content for routing scripts with body
	// access. It is shared by every recipient context, so each kind of
	// content is parsed at most once per message, and only when a script
	// reads it.
	content mailfacts.Content
	// headers and auth are the message's parsed headers and authentication results.
	headers mail.Headers
	auth    mailfacts.Auth
}

// maxConcurrentListenerScans bounds how many listener scans of one message run
// at once, so a message for many tenants cannot fan out unbounded Rspamd load.
const maxConcurrentListenerScans = 4

// pendingContext is one recipient context gathered before its script runs.
type pendingContext struct {
	recipient acceptedRecipient
	listener  db.Listener
	scan      *listenerScan
	facts     *mailfacts.Facts
	sets      recipientsets.Source
}

// recipientScans holds a transaction's recipient contexts while their
// listener scans run in the background, alongside authentication.
type recipientScans struct {
	pending []pendingContext
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	errOnce sync.Once
	err     error
}

// wait blocks until every scan finished and returns the first lookup error.
// Scan results are safe to read after it returns.
func (r *recipientScans) wait() error {
	r.wg.Wait()
	return r.err
}

// stop cancels unfinished scans and waits for them, so no scan outlives the
// DATA command or the spooled message it reads.
func (r *recipientScans) stop() {
	r.cancel()
	r.wg.Wait()
}

// startRecipientScans resolves each recipient's listener and starts one
// Rspamd scan per listener in the background. Recipients on one listener
// share its tenant Bayes corpus and therefore its verdict, so the message is
// scanned once per listener, not once per recipient. Callers must call stop.
func (s *session) startRecipientScans(ctx context.Context, rawMessage rawMessageSource) (*recipientScans, error) {
	ctx, cancel := context.WithCancel(ctx)
	scans := &recipientScans{pending: make([]pendingContext, 0, len(s.acceptedRecipients)), cancel: cancel}
	listenerScans := make([]*listenerScan, 0, 1)
	scanByListener := make(map[uuid.UUID]*listenerScan, 1)
	for _, recipient := range s.acceptedRecipients {
		listener, err := s.routes.GetListener(ctx, recipient.route.MtaListenerID)
		if err != nil {
			cancel()
			return nil, fmt.Errorf("get listener %s: %w", recipient.route.MtaListenerID, err)
		}
		if listener.ListenerType != "mta" {
			cancel()
			return nil, fmt.Errorf("listener %s has unexpected type %q", listener.ID, listener.ListenerType)
		}
		scan := scanByListener[listener.ID]
		if scan == nil {
			scan = &listenerScan{tenantID: recipient.route.TenantID, listener: listener, verdicts: mailfacts.Verdicts{IsSkipped: true}}
			scanByListener[listener.ID] = scan
			listenerScans = append(listenerScans, scan)
		}
		scan.rcpts = append(scan.rcpts, recipient.address)
		scans.pending = append(scans.pending, pendingContext{recipient: recipient, listener: listener, scan: scan})
	}
	if s.verdicts == nil {
		return scans, nil
	}
	slots := make(chan struct{}, maxConcurrentListenerScans)
	for _, scan := range listenerScans {
		scans.wg.Go(func() {
			// The SMTP server recovers panics only on the connection goroutine,
			// so a panic here becomes this transaction's 451, not a crash.
			defer func() {
				if r := recover(); r != nil {
					scans.errOnce.Do(func() { scans.err = fmt.Errorf("scan listener %s panicked: %v", scan.listener.ID, r) })
					cancel()
				}
			}()
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				// Reached only when a sibling lookup already failed the
				// transaction or the client went away; DATA answers 451.
				scans.errOnce.Do(func() { scans.err = fmt.Errorf("scan listener %s: %w", scan.listener.ID, ctx.Err()) })
				return
			}
			defer func() { <-slots }()
			if err := s.scanListener(ctx, rawMessage, scan); err != nil {
				scans.errOnce.Do(func() { scans.err = err })
				cancel()
			}
		})
	}
	return scans, nil
}

func (s *session) resolveRecipientContexts(ctx context.Context, scans *recipientScans, message messageFacts) ([]recipientContext, error) {
	ctx, span := s.startSpanFromContext(
		ctx,
		"smtp.mta.resolve_recipient_contexts",
		attribute.Int("corbie.smtp.recipient_count", len(s.acceptedRecipients)),
		attribute.Bool("corbie.smtp.verdict_scanning_enabled", s.verdicts != nil),
	)
	defer span.End()

	contexts := make([]recipientContext, 0, len(s.acceptedRecipients))
	recipientSetSources := make(map[uuid.UUID]recipientsets.Source)
	recipientSetResolver, _ := s.routes.(recipientSetSnapshotResolver)
	forwardDestinations, _ := s.routes.(smtpForwardDestinationResolver)
	// Gather every context's facts first, so verdict scanning, listener
	// lookups, and fact building never spend the routing budget.
	if err := scans.wait(); err != nil {
		recordSpanError(span, err)
		return nil, err
	}
	pending := scans.pending
	for i := range pending {
		p := &pending[i]
		facts, err := s.recipientFacts(ctx, p.recipient, p.listener, p.scan.verdicts, message)
		if err != nil {
			wrappedErr := fmt.Errorf("build routing facts for listener %s: %w", p.listener.ID, err)
			recordSpanError(span, wrappedErr)
			return nil, wrappedErr
		}
		p.facts = facts
		if recipientSetResolver != nil {
			tenantID := p.recipient.route.TenantID
			sets := recipientSetSources[tenantID]
			if sets == nil {
				sets = recipientsets.NewLazySource(func() (recipientsets.Snapshot, error) {
					return recipientSetResolver.RecipientSetSnapshot(ctx, tenantID)
				})
				recipientSetSources[tenantID] = sets
			}
			p.sets = sets
		}
	}

	// One routing budget covers every script invocation of the transaction,
	// so slow scripts cannot hold the DATA window open per recipient.
	routingDeadline := time.Now().Add(mailpolicy.TransactionBudget)
	// Recipients on one listener run the same revision; identical corbie.http
	// calls among them reach the endpoint once.
	httpCache := mailpolicy.NewHTTPCache()
	for _, p := range pending {
		recipient, listener := p.recipient, p.listener
		outcome, err := s.evaluator.Evaluate(ctx, routingruntime.Listener{ID: listener.ID, TenantID: recipient.route.TenantID}, routingruntime.Input{
			Facts: p.facts, Sets: p.sets, Deadline: routingDeadline, HTTPCache: httpCache,
		})
		if err != nil {
			wrappedErr := fmt.Errorf("evaluate routing script for listener %s: %w", listener.ID, err)
			recordSpanError(span, wrappedErr)
			return nil, wrappedErr
		}
		decision, err := resolveScriptOutcome(ctx, forwardDestinations, recipient.route.TenantID, recipient.address, outcome)
		if err != nil {
			wrappedErr := fmt.Errorf("resolve routing outcome for listener %s: %w", listener.ID, err)
			recordSpanError(span, wrappedErr)
			return nil, wrappedErr
		}

		contexts = append(contexts, recipientContext{
			recipient: recipient,
			listener:  listener,
			decision:  decision,
			verdicts:  mtaVerdictsProto(p.scan.verdicts),
			// The scan unit is counted through the listener's acceptance ledger
			// event, so only scans of accepted mail count usage.
			rspamdScanned: p.scan.countsUsage,
		})
	}

	span.SetAttributes(attribute.Int("corbie.smtp.context_count", len(contexts)))

	return contexts, nil
}

// listenerScan is one Rspamd scan covering every recipient of a listener.
type listenerScan struct {
	tenantID uuid.UUID
	listener db.Listener
	rcpts    []string
	verdicts mailfacts.Verdicts
	// countsUsage reports a scan that completed for a feature-enabled
	// listener, which counts one rspamd.scan_unit when the listener's
	// recipients are accepted.
	countsUsage bool
}

// scanListener scans the message once for a listener when both the listener
// setting and the tenant's inbound_spam_scan feature allow it. A failed scan is
// not fatal: scripts see verdicts.error and decide.
func (s *session) scanListener(ctx context.Context, rawMessage rawMessageSource, scan *listenerScan) error {
	if !scan.listener.RspamdScanningEnabled {
		s.metrics.recordRspamdScan(ctx, "skipped_listener")
		return nil
	}
	enabled, err := s.routes.GetTenantFeature(ctx, db.GetTenantFeatureParams{TenantID: scan.tenantID, Feature: featureInboundSpamScan})
	if err != nil {
		return fmt.Errorf("get Rspamd entitlement for tenant %s: %w", scan.tenantID, err)
	}
	if !enabled {
		s.metrics.recordRspamdScan(ctx, "skipped_entitlement")
		return nil
	}
	verdicts, err := s.verdicts.Scan(ctx, rawMessage, rspamd.ScanRequest{
		User:    fmt.Sprintf("%s:%s", scan.tenantID, scan.listener.ID),
		From:    s.mailFrom,
		Rcpt:    scan.rcpts,
		IP:      ipString(remoteAddr(s.conn)),
		Helo:    ehloName(s.conn),
		QueueID: s.sessionID,
	})
	scan.verdicts = verdicts
	if err != nil && ctx.Err() != nil {
		// The transaction was already failed (a sibling lookup error) or the
		// client went away; this is not an Rspamd failure.
		s.metrics.recordRspamdScan(ctx, "cancelled")
		return nil
	}
	if err != nil {
		s.metrics.recordRspamdScan(ctx, "error")
		telemetry.LoggerWithTrace(s.logger, ctx).Warn(
			"rspamd scan failed for smtp mta listener",
			"listener_id", scan.listener.ID.String(),
			"tenant_id", scan.tenantID.String(),
			"recipient_count", len(scan.rcpts),
			"err", err,
		)
		return nil
	}
	s.metrics.recordRspamdScan(ctx, "success")
	scan.countsUsage = true
	return nil
}

// recipientFacts builds the fact model for one recipient context.
func (s *session) recipientFacts(ctx context.Context, recipient acceptedRecipient, listener db.Listener, verdicts mailfacts.Verdicts, message messageFacts) (*mailfacts.Facts, error) {
	slug, err := s.evaluator.TenantSlug(ctx, recipient.route.TenantID)
	if err != nil {
		return nil, err
	}
	localPart := recipient.address
	if at := strings.LastIndexByte(localPart, '@'); at >= 0 {
		localPart = localPart[:at]
	}
	facts := &mailfacts.Facts{
		ListenerID: listener.ID, ListenerType: mailfacts.ListenerMTA, ListenerStream: listener.StreamType,
		ListenerDisplayName: listener.DisplayName, TenantID: recipient.route.TenantID, TenantSlug: slug,
		MessageRef: message.ref, SizeBytes: message.headerBytes + message.bodyBytes, HeaderBytes: message.headerBytes,
		BodyBytes: message.bodyBytes, BodyKnown: true, Has8Bit: message.has8Bit, BodyType: string(s.bodyType),
		MailFrom: s.mailFrom, RcptTo: s.listenerRecipients(listener, recipient), Rcpt: recipient.address,
		RouteDomain:    strings.ToLower(strings.TrimSpace(recipient.route.DomainName)),
		RouteLocalPart: localPart,
		Headers:        message.headers,
		Auth:           &message.auth,
		Verdicts:       &verdicts,
		Session: mailfacts.Session{
			RemoteAddr: remoteAddr(s.conn),
			TLSActive:  s.conn != nil && s.conn.TLS() != nil,
			TLSVersion: tlsVersion(s.conn),
			EHLOName:   strings.TrimSpace(ehloName(s.conn)),
		},
		ReceivedAt: message.receivedAt,
	}
	if listener.ScriptBodyAccess {
		facts.Content = message.content
	}
	return facts, nil
}

// listenerRecipients returns the transaction's accepted recipients routed to the current
// listener and workspace. One SMTP transaction can carry recipients for several listeners or
// workspaces, and those must never appear in the current recipient's facts.
func (s *session) listenerRecipients(listener db.Listener, current acceptedRecipient) []string {
	recipients := make([]string, 0, len(s.acceptedRecipients))
	foundCurrent := false
	for _, recipient := range s.acceptedRecipients {
		if recipient.route.MtaListenerID != listener.ID || recipient.route.TenantID != current.route.TenantID {
			continue
		}
		recipients = append(recipients, recipient.address)
		if recipient.address == current.address {
			foundCurrent = true
		}
	}
	if !foundCurrent {
		recipients = append(recipients, current.address)
	}
	return recipients
}

func ehloName(conn *ravenserver.Conn) string {
	if conn == nil {
		return ""
	}
	return conn.Hostname
}

// spfPrefetch is an SPF check running ahead of DATA. Its goroutine writes
// outcome and then closes done; it stops early when cancel is called.
type spfPrefetch struct {
	input   authenticationVerifierInput
	done    chan struct{}
	outcome spfOutcome
	cancel  context.CancelFunc
}

func (s *session) authenticationInput() authenticationVerifierInput {
	return authenticationVerifierInput{
		MailFrom:      s.mailFrom,
		EHLOName:      ehloName(s.conn),
		RemoteAddr:    remoteAddr(s.conn),
		LocalAddr:     localAddr(s.conn),
		LocalHostname: s.domain,
	}
}

// startSPFPrefetch starts the transaction's SPF check once, when its first
// recipient that DATA will authenticate is accepted. Starting at RCPT rather
// than MAIL keeps transactions whose recipients are all refused from costing
// SPF lookups. The check belongs to the transaction: MAIL, RSET, and QUIT
// cancel it through stopSPFPrefetch.
func (s *session) startSPFPrefetch() {
	if s.spf != nil {
		return
	}
	verifier, ok := s.auth.(spfVerifier)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(s.ctx)
	prefetch := &spfPrefetch{input: s.authenticationInput(), done: make(chan struct{}), cancel: cancel}
	s.spf = prefetch
	go func() {
		defer close(prefetch.done)
		// The SMTP server recovers panics only on the connection goroutine;
		// a panic here becomes an SPF temperror instead of a crash.
		defer func() {
			if r := recover(); r != nil {
				prefetch.outcome = spfOutcome{received: spf.Received{Result: spf.StatusTemperror}, err: fmt.Errorf("spf check panicked: %v", r)}
			}
		}()
		prefetch.outcome = verifier.VerifySPF(ctx, prefetch.input)
	}()
}

// stopSPFPrefetch cancels the transaction's SPF check. It does not wait: the
// goroutine only writes its own spfPrefetch and exits once its lookup sees
// the cancellation.
func (s *session) stopSPFPrefetch() {
	if s.spf == nil {
		return
	}
	s.spf.cancel()
	s.spf = nil
}

// prefetchedSPF waits for the transaction's SPF check when it was computed
// for the same input, and returns nil (so Verify checks SPF itself) when no
// check is running or the input changed.
func (s *session) prefetchedSPF(ctx context.Context, input authenticationVerifierInput) *spfOutcome {
	prefetch := s.spf
	if prefetch == nil || prefetch.input != input {
		return nil
	}
	select {
	case <-prefetch.done:
		outcome := prefetch.outcome
		return &outcome
	case <-ctx.Done():
		return nil
	}
}

// Reset implements the Reset control-plane operation for the calling tenant.
func (s *session) Reset() {
	s.stopSPFPrefetch()
	s.mailFrom = ""
	s.acceptedRecipients = nil
	s.bodyType = ravenserver.Body7Bit
	s.requiresUTF8 = false
	s.requireTLS = false
	s.deliveryBy = nil
	s.dsnReturn = ""
	s.dsnEnvelopeID = ""
	s.transactionRef = ""
	s.dataSuccessResponse = ""
}

func mtaDataFailureNeedsSupportReference(err error, reason string) bool {
	if err == nil || reason == "rate_limited" || reason == "routing_reject" {
		return false
	}
	if smtpErr, ok := errors.AsType[*ravenserver.SMTPError](err); ok {
		return smtpErr.Temporary()
	}
	return true
}

func smtpErrorWithSupportReference(err error, supportRef string) error {
	if err == nil || supportRef == "" {
		return err
	}
	if smtpErr, ok := errors.AsType[*ravenserver.SMTPError](err); ok {
		result := *smtpErr
		if result.Message == "" {
			result.Message = "temporary server failure"
		}
		result.Message += "; support_ref=" + supportRef
		return &result
	}
	return &ravenserver.SMTPError{
		Code:         451,
		EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
		Message:      "temporary server failure; support_ref=" + supportRef,
	}
}

// queueFailureMessage describes which queuing stage failed for the SMTP client.
// A build failure means no task exists yet; a publish failure means the tasks
// were built but could not all be made durable.
func queueFailureMessage(sideEffectTaskCount, relayTaskCount, autoReplyTaskCount int, sideEffectBuildFailure bool) string {
	if sideEffectBuildFailure {
		return "unable to queue message side effects"
	}
	if sideEffectTaskCount == 0 && relayTaskCount > 0 && autoReplyTaskCount == 0 {
		return "unable to queue message for relay"
	}
	if sideEffectTaskCount == 0 && relayTaskCount == 0 && autoReplyTaskCount > 0 {
		return "unable to queue auto reply"
	}
	return "unable to queue message tasks"
}

// Logout implements the Logout control-plane operation for the calling tenant.
func (s *session) Logout() error {
	s.stopSPFPrefetch()
	s.metrics.addActiveSession(s.ctx, -1)
	s.capacity.Leave()
	for _, reservation := range s.rateLimitReservations {
		if reservation == nil {
			continue
		}
		if err := reservation.Release(context.Background()); err != nil {
			telemetry.LoggerWithTrace(s.logger, s.ctx).Warn("failed to release smtp mta session rate limit reservation", "err", err)
		}
	}
	s.rateLimitReservations = nil
	if s.span != nil {
		s.span.SetAttributes(
			attribute.Int("corbie.smtp.accepted_messages", s.acceptedMessages),
			attribute.Int("corbie.smtp.accepted_recipient_count", len(s.acceptedRecipients)),
		)
		s.span.End()
	}

	telemetry.LoggerWithTrace(s.logger, s.ctx).Debug(
		"smtp mta session closed",
		"accepted_messages", s.acceptedMessages,
		"accepted_recipient_count", len(s.acceptedRecipients),
	)
	return nil
}

func (s *session) checkTenantSuspension(ctx context.Context, tenantID uuid.UUID) error {
	if s.tenantState == nil || tenantID == uuid.Nil() {
		return nil
	}
	holds, err := s.tenantState.GetTenantHolds(ctx, tenantID)
	if err != nil {
		telemetry.LoggerWithTrace(s.logger, ctx).Warn("failed to check tenant suspension", "tenant_id", tenantID, "err", err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to verify tenant state",
		}
	}
	if !holds.Access {
		return nil
	}
	telemetry.LoggerWithTrace(s.logger, ctx).Warn("rejected smtp mta recipient", "tenant_id", tenantID.String(), "reason", holdReasonAccess)
	return &ravenserver.SMTPError{
		Code:         550,
		EnhancedCode: ravenserver.EnhancedCode{5, 7, 1},
		Message:      "tenant suspended",
	}
}

type metrics struct {
	activeSessions        otelmetric.Int64UpDownCounter
	commandTotal          otelmetric.Int64Counter
	commandDuration       otelmetric.Float64Histogram
	acceptedMessages      otelmetric.Int64Counter
	acceptedMessageSize   otelmetric.Int64Histogram
	recipientCount        otelmetric.Int64Histogram
	contextCount          otelmetric.Int64Histogram
	egressTasks           otelmetric.Int64Counter
	contextOutcomes       otelmetric.Int64Counter
	rspamdScans           otelmetric.Int64Counter
	autoReplySuppressions otelmetric.Int64Counter
}

func newMetrics(meter otelmetric.Meter) (metrics, error) {
	activeSessions, err := meter.Int64UpDownCounter(
		metricActiveSessions,
		otelmetric.WithDescription("Number of currently active SMTP MTA sessions."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create active sessions counter: %w", err)
	}

	commandTotal, err := meter.Int64Counter(
		metricCommandTotal,
		otelmetric.WithDescription("Count of SMTP MTA commands by command, outcome, and reason."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create command counter: %w", err)
	}

	commandDuration, err := meter.Float64Histogram(
		metricCommandDuration,
		otelmetric.WithDescription("SMTP MTA command durations in seconds."),
		otelmetric.WithUnit("s"),
		telemetry.FastDuration(),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create command duration histogram: %w", err)
	}

	m := metrics{
		activeSessions:  activeSessions,
		commandTotal:    commandTotal,
		commandDuration: commandDuration,
	}
	if err := addMessageMetrics(meter, &m); err != nil {
		return metrics{}, err
	}
	return m, nil
}

// addMessageMetrics creates the instruments that describe accepted messages and what became of
// them.
func addMessageMetrics(meter otelmetric.Meter, m *metrics) error {
	var err error
	m.acceptedMessages, err = meter.Int64Counter(
		metricAcceptedMessages,
		otelmetric.WithDescription("Count of accepted SMTP MTA messages."),
	)
	if err != nil {
		return fmt.Errorf("create accepted messages counter: %w", err)
	}

	m.acceptedMessageSize, err = meter.Int64Histogram(
		metricAcceptedMsgSize,
		otelmetric.WithDescription("Accepted SMTP MTA message sizes in bytes."),
		otelmetric.WithUnit("By"),
		telemetry.Size(),
	)
	if err != nil {
		return fmt.Errorf("create accepted message size histogram: %w", err)
	}

	m.recipientCount, err = meter.Int64Histogram(
		metricRecipientCount,
		otelmetric.WithDescription("Recipient counts for accepted SMTP MTA messages."),
		otelmetric.WithUnit("{recipient}"),
		telemetry.Count(),
	)
	if err != nil {
		return fmt.Errorf("create recipient count histogram: %w", err)
	}

	m.contextCount, err = meter.Int64Histogram(
		metricContextCount,
		otelmetric.WithDescription("Recipient routing context counts for accepted SMTP MTA messages."),
		otelmetric.WithUnit("{context}"),
		telemetry.Count(),
	)
	if err != nil {
		return fmt.Errorf("create context count histogram: %w", err)
	}

	m.egressTasks, err = meter.Int64Counter(
		metricEgressTasks,
		otelmetric.WithDescription("Total SMTP MTA egress tasks published by task type."),
		otelmetric.WithUnit("{task}"),
	)
	if err != nil {
		return fmt.Errorf("create egress task counter: %w", err)
	}

	m.contextOutcomes, err = meter.Int64Counter(
		metricContextOutcomes,
		otelmetric.WithDescription("Count of SMTP MTA routing context outcomes by disposition and terminal action."),
	)
	if err != nil {
		return fmt.Errorf("create routing context outcomes counter: %w", err)
	}

	m.rspamdScans, err = meter.Int64Counter(
		metricRspamdScans,
		otelmetric.WithDescription("Count of SMTP MTA Rspamd scan outcomes and entitlement skips."),
	)
	if err != nil {
		return fmt.Errorf("create rspamd scan counter: %w", err)
	}

	m.autoReplySuppressions, err = meter.Int64Counter(
		metricAutoReplySuppressions,
		otelmetric.WithDescription("Count of suppressed SMTP MTA auto-replies by reason."),
	)
	if err != nil {
		return fmt.Errorf("create auto-reply suppression counter: %w", err)
	}
	return nil
}

func (m metrics) addActiveSession(ctx context.Context, delta int64) {
	if m.activeSessions == nil {
		return
	}
	m.activeSessions.Add(ctx, delta)
}

func (m metrics) recordCommand(ctx context.Context, command string, duration time.Duration, outcome, reason string) {
	attrs := []attribute.KeyValue{
		attribute.String("command", strings.ToUpper(command)),
		attribute.String("outcome", outcome),
	}
	if reason != "" {
		attrs = append(attrs, attribute.String("reason", reason))
	}
	if m.commandTotal != nil {
		m.commandTotal.Add(ctx, 1, otelmetric.WithAttributes(attrs...))
	}
	if m.commandDuration != nil {
		m.commandDuration.Record(ctx, duration.Seconds(), otelmetric.WithAttributes(attrs...))
	}
}

func (m metrics) recordAcceptedMessage(ctx context.Context, bytes int64, recipientCount int, contextCount int) {
	if m.acceptedMessages != nil {
		m.acceptedMessages.Add(ctx, 1)
	}
	if m.acceptedMessageSize != nil {
		m.acceptedMessageSize.Record(ctx, bytes)
	}
	if m.recipientCount != nil {
		m.recipientCount.Record(ctx, int64(recipientCount))
	}
	if m.contextCount != nil {
		m.contextCount.Record(ctx, int64(contextCount))
	}
}

func (m metrics) recordEgressTaskCount(ctx context.Context, taskType string, count int) {
	if m.egressTasks == nil || count <= 0 {
		return
	}
	m.egressTasks.Add(ctx, int64(count), otelmetric.WithAttributes(attribute.String("task_type", taskType)))
}

func (m metrics) recordContextOutcome(ctx context.Context, disposition, terminalAction string, usedListenerDefault bool) {
	if m.contextOutcomes == nil {
		return
	}

	attrs := make([]attribute.KeyValue, 0, 3)
	if disposition != "" {
		attrs = append(attrs, attribute.String("disposition", disposition))
	}
	if terminalAction != "" {
		attrs = append(attrs, attribute.String("terminal_action", terminalAction))
	}
	attrs = append(attrs, attribute.Bool("used_listener_default", usedListenerDefault))
	m.contextOutcomes.Add(ctx, 1, otelmetric.WithAttributes(attrs...))
}

func (m metrics) recordRspamdScan(ctx context.Context, outcome string) {
	if m.rspamdScans == nil || outcome == "" {
		return
	}
	m.rspamdScans.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("outcome", outcome)))
}

func (m metrics) recordAutoReplySuppression(ctx context.Context, reason string) {
	if m.autoReplySuppressions == nil || reason == "" {
		return
	}
	m.autoReplySuppressions.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("reason", reason)))
}

func mtaCommandOutcome(err error) string {
	var smtpErr *ravenserver.SMTPError
	switch {
	case err == nil:
		return "accepted"
	case errors.As(err, &smtpErr):
		switch {
		case smtpErr.Code >= 500:
			return "rejected"
		case smtpErr.Code >= 400:
			return "temporary_failure"
		default:
			return "error"
		}
	default:
		return "error"
	}
}

func buildRawMessage(headers ravenserver.MessageHeaders, body []byte) []byte {
	trimmedHeaders := bytes.TrimRight(headers, "\r\n")
	raw := make([]byte, 0, len(trimmedHeaders)+4+len(body))
	raw = append(raw, trimmedHeaders...)
	raw = append(raw, '\r', '\n', '\r', '\n')
	raw = append(raw, body...)
	return raw
}

func ipString(addr string) string {
	ip := parseIPFromAddr(addr)
	if ip == nil {
		return ""
	}
	return ip.String()
}

func (s *session) startSpan(name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return s.startSpanFromContext(s.ctx, name, attrs...)
}

func (s *session) finishCommand(ctx context.Context, span trace.Span, command string, startedAt time.Time, err error, reason string) {
	outcome := mtaCommandOutcome(err)
	attrs := []attribute.KeyValue{
		attribute.String("corbie.smtp.command", strings.ToUpper(command)),
		attribute.String("corbie.smtp.command_outcome", outcome),
	}
	if reason != "" {
		attrs = append(attrs,
			attribute.String("corbie.smtp.command_reason", reason),
			attribute.String("corbie.smtp.rejection_reason", reason),
		)
	}
	if span != nil {
		span.SetAttributes(attrs...)
		span.End()
	}
	s.metrics.recordCommand(ctx, command, time.Since(startedAt), outcome, reason)
}

func (s *session) startSpanFromContext(parent context.Context, name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	ctx := parent
	if ctx == nil {
		ctx = s.ctx
	}
	if ctx == nil {
		ctx = context.Background()
	}
	tracer := s.tracer
	if tracer == nil {
		tracer = otel.Tracer(instrumentationName)
	}

	baseAttrs := []attribute.KeyValue{
		attribute.String("corbie.smtp.session_id", s.sessionID),
		attribute.String("corbie.smtp.remote_addr", remoteAddr(s.conn)),
		attribute.String("corbie.smtp.local_addr", localAddr(s.conn)),
		attribute.Bool("corbie.smtp.tls_active", s.conn != nil && s.conn.TLS() != nil),
	}
	if tlsVersion := tlsVersion(s.conn); tlsVersion != "" {
		baseAttrs = append(baseAttrs, attribute.String("corbie.smtp.tls_version", tlsVersion))
	}

	return tracer.Start(ctx, name, trace.WithAttributes(append(baseAttrs, attrs...)...))
}

func recordSpanError(span trace.Span, err error) {
	if err == nil {
		return
	}
	telemetry.RecordSpanError(span, err)
}

func remoteAddr(conn *ravenserver.Conn) string {
	if conn == nil || conn.RemoteAddr() == nil {
		return ""
	}
	return conn.RemoteAddr().String()
}

func localAddr(conn *ravenserver.Conn) string {
	if conn == nil || conn.LocalAddr() == nil {
		return ""
	}
	return conn.LocalAddr().String()
}

func tlsVersion(conn *ravenserver.Conn) string {
	if conn == nil || conn.TLS() == nil {
		return ""
	}

	switch conn.TLS().Version {
	case tls.VersionTLS10:
		return "TLS1.0"
	case tls.VersionTLS11:
		return "TLS1.1"
	case tls.VersionTLS12:
		return "TLS1.2"
	case tls.VersionTLS13:
		return "TLS1.3"
	default:
		return fmt.Sprintf("0x%x", conn.TLS().Version)
	}
}

type ravenLogger struct {
	logger *slog.Logger
}

// Printf implements the Printf control-plane operation for the calling tenant.
func (l ravenLogger) Printf(format string, v ...any) {
	l.logger.Error(fmt.Sprintf(format, v...))
}

// Println implements the Println control-plane operation for the calling tenant.
func (l ravenLogger) Println(v ...any) {
	l.logger.Error(strings.TrimSpace(fmt.Sprintln(v...)))
}
