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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"
	"github.com/synqronlabs/raven/spf"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/mailaddr"
	"corbie.sh/mail/mailbody"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/mail/smtputf8"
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
	instrumentationName         = "github.com/synqronlabs/mxraven/internal/services/smtp-mta"
	deliveryByMinSeconds        = 300
	metricActiveSessions        = "corbie.smtp_mta.active_sessions"
	metricCommandTotal          = "corbie.smtp_mta.command_total"
	metricCommandDuration       = "corbie.smtp_mta.command_duration"
	metricAcceptedMessages      = "corbie.smtp_mta.accepted_messages_total"
	metricAcceptedMsgSize       = "corbie.smtp_mta.accepted_message_size"
	metricRecipientCount        = "corbie.smtp_mta.recipient_count"
	metricContextCount          = "corbie.smtp_mta.context_count"
	metricEgressTasks           = "corbie.smtp_mta.egress_tasks_total"
	metricContextOutcomes       = "corbie.smtp_mta.routing_context_outcomes_total"
	metricRspamdScans           = "corbie.smtp_mta.rspamd_scans_total"
	metricAutoReplySuppressions = "corbie.smtp_mta.auto_reply_suppressions_total"
)

var errFeedbackReportTooLarge = errors.New("feedback report too large")

type inboundRouteResolver interface {
	GetInboundRouteByDomain(ctx context.Context, domainName string) (db.InboundRoute, error)
	GetListener(ctx context.Context, id uuid.UUID) (db.Listener, error)
	ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.IpPool, error)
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

// New constructs the STARTTLS-enabled inbound MTA service. scripts evaluates listener routing
// scripts; without it every normal recipient defers with 451.
func New(ctx context.Context, logger *slog.Logger, boot *config.Bootstrap, secretProvider config.SecretProvider, queries db.Querier, pub messaging.Publisher, listenerCfg config.SMTPMTA, acceptance Acceptance, rspamdCfg config.Rspamd, feedbackCfg config.SMTPFeedback, scripts *routingruntime.Runtime, notificationOptions ...mailnotify.ProducerOptions) (*Service, error) {
	if boot == nil {
		return nil, fmt.Errorf("smtp mta: bootstrap config is nil")
	}
	if secretProvider == nil {
		return nil, fmt.Errorf("smtp mta: secret provider is nil")
	}
	if queries == nil {
		return nil, fmt.Errorf("smtp mta: database queries are nil")
	}
	if pub == nil {
		return nil, fmt.Errorf("smtp mta: egress publisher is nil")
	}
	if acceptance.Acceptor == nil {
		return nil, fmt.Errorf("smtp mta: acceptor is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("component", "smtp_mta")
	resolvedListenerCfg, err := config.ResolveSMTPMTA(listenerCfg)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: listener config: %w", err)
	}

	tracer := otel.Tracer(instrumentationName)
	tlsReloader, err := tlsreload.New(ctx, tlsreload.Options{
		Hostname:        resolvedListenerCfg.Domain,
		RefreshInterval: time.Duration(resolvedListenerCfg.TLS.RefreshIntervalSeconds) * time.Second,
		LoadSecret: func(ctx context.Context) (map[string]any, error) {
			secretData, err := config.ReadTLSSecret(ctx, secretProvider, "smtp-mta", resolvedListenerCfg.TLS.SecretPath)
			if err != nil {
				return nil, fmt.Errorf("read tls secret %q: %w", resolvedListenerCfg.TLS.SecretPath, err)
			}
			return secretData, nil
		},
		Logger: logger.With("component", "tls_certificate"),
		Tracer: tracer,
	})
	if err != nil {
		return nil, fmt.Errorf("smtp mta: tls config: %w", err)
	}
	acceptCfg, err := config.ResolveAccept(acceptance.Config)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: accept config: %w", err)
	}
	rspamdCfg, err = config.ResolveRspamd(rspamdCfg)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: rspamd config: %w", err)
	}

	var scanner verdictScanner
	if rspamdCfg.Enabled {
		client, err := rspamd.New(rspamd.Config{
			Addr:           rspamdCfg.Addr,
			ControllerAddr: rspamdCfg.ControllerAddr,
			Timeout:        time.Duration(rspamdCfg.TimeoutSeconds) * time.Second,
			TLSCAFile:      rspamdCfg.TLSCAFile,
		})
		if err != nil {
			return nil, fmt.Errorf("smtp mta: rspamd client: %w", err)
		}
		scanner = newVerdictScanner(client)
	}

	cachedQueries := newCachedInboundRouteResolver(queries)
	rateLimiter, err := newAdmissionLimiterFromConfig(ctx, resolvedListenerCfg.RateLimits)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: rate limiter: %w", err)
	}
	policyResolver := newDBMTARateLimitPolicyResolver(
		queries,
		resolvedListenerCfg.RateLimits.DefaultPolicy,
		time.Duration(resolvedListenerCfg.RateLimits.PolicyCacheTTLSeconds)*time.Second,
	)
	forwardingSRS, err := newForwardingSRSValidator(acceptCfg.PlatformSigning)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: forwarding SRS: %w", err)
	}
	if forwardingSRS == nil {
		return nil, fmt.Errorf("smtp mta: forwarding SRS is not configured")
	}
	service, err := newService(
		logger,
		resolvedListenerCfg,
		tlsReloader.TLSConfig(),
		acceptCfg.Scratch.Dir,
		cachedQueries,
		pub,
		tracer,
		scanner,
		config.ResolveSMTPFeedbackIngress(feedbackCfg),
		withRateLimits(rateLimiter, policyResolver, resolvedListenerCfg.RateLimits),
		withForwardingSRS(forwardingSRS, acceptCfg.PlatformSigning.Domain),
		withAcceptor(acceptance.Acceptor),
		withCapacity(acceptCfg.MaxSessions, acceptCfg.Scratch.MaxBytes),
		withNotifications(firstNotificationOptions(notificationOptions)),
		withScripts(scripts),
	)
	if err != nil {
		return nil, err
	}
	service.tlsReloader = tlsReloader
	tlsReloader.Start(ctx)
	return service, nil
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

func firstNotificationOptions(options []mailnotify.ProducerOptions) mailnotify.ProducerOptions {
	if len(options) == 0 {
		return mailnotify.ProducerOptions{}
	}
	return options[0]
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

func newService(
	logger *slog.Logger,
	listenerCfg config.SMTPMTA,
	tlsConfig *tls.Config,
	scratchDir string,
	routes inboundRouteResolver,
	pub messaging.Publisher,
	tracer trace.Tracer,
	verdicts verdictScanner,
	feedbackCfg config.SMTPFeedback,
	opts ...serviceOption,
) (*Service, error) {
	if routes == nil {
		return nil, fmt.Errorf("smtp mta: inbound route resolver is nil")
	}
	if pub == nil {
		return nil, fmt.Errorf("smtp mta: egress publisher is nil")
	}
	if tlsConfig == nil {
		return nil, fmt.Errorf("smtp mta: tls config is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if tracer == nil {
		tracer = otel.Tracer(instrumentationName)
	}

	resolvedScratchDir, err := ensureScratchRoot(scratchDir)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: scratch directory: %w", err)
	}

	resolvedCfg, err := config.ResolveSMTPMTA(listenerCfg)
	if err != nil {
		return nil, fmt.Errorf("smtp mta: listener config: %w", err)
	}
	feedbackCfg = config.ResolveSMTPFeedbackIngress(feedbackCfg)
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
		logger:           logger,
		tracer:           tracer,
		metrics:          metrics,
		domain:           resolvedCfg.Domain,
		scratchDir:       resolvedScratchDir,
		routes:           routes,
		publisher:        pub,
		evaluator:        serviceOpts.scripts,
		auth:             auth,
		tenantState:      tenantSuspensionStoreFromRoutes(routes),
		verdicts:         verdicts,
		feedback:         feedbackCfg,
		limits:           serviceOpts.rateLimiter,
		policies:         serviceOpts.policies,
		limitCfg:         serviceOpts.rateLimitCfg,
		forwardingSRS:    serviceOpts.forwardingSRS,
		forwardingDomain: serviceOpts.forwardingDomain,
		acceptor:         serviceOpts.acceptor,
		capacity:         serviceOpts.capacity,
		notifications:    serviceOpts.notifications,
		faultReports:     newFaultReporter(),
	}, smtpServerConfig(resolvedCfg, tlsConfig, logger))

	return &Service{
		logger:      logger,
		server:      srv,
		addr:        resolvedCfg.Addr,
		domain:      resolvedCfg.Domain,
		rateLimiter: serviceOpts.rateLimiter,
		outbox:      &generatedoutbox.Dispatcher{Owner: "smtp-mta", Store: routes, Publisher: pub, Logger: logger},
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
	sessionID := uuid.NewString()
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
	ctx, span := s.startSpan("smtp.mta.mail", attribute.String("corbie.smtp.mail_from", from))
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
	ctx, span := s.startSpan("smtp.mta.rcpt", attribute.String("corbie.smtp.recipient", to))
	commandStartedAt := time.Now()
	commandReason := ""
	defer func() {
		s.finishCommand(ctx, span, "RCPT", commandStartedAt, resultErr, commandReason)
	}()

	if err := s.applyRateLimit(ctx, []rateLimitBucket{sourceRateLimitBucket(s.limitCfg, s.sourceIP(), "rcpt", 0)}); err != nil {
		commandReason = "rate_limited"
		recordSpanError(span, err)
		return smtpRateLimitCommandError(err)
	}

	parsedRecipient, err := mailaddr.ParseEnvelope(to)
	if err != nil {
		if limitErr := s.applyRateLimit(ctx, []rateLimitBucket{sourceRateLimitBucket(s.limitCfg, s.sourceIP(), "invalid_recipient", 0)}); limitErr != nil {
			commandReason = "rate_limited_invalid_recipient"
			recordSpanError(span, limitErr)
			return smtpRateLimitCommandError(limitErr)
		}
		commandReason = "invalid_recipient_syntax"
		rejectedErr := &ravenserver.SMTPError{
			Code:         553,
			EnhancedCode: ravenserver.EnhancedCode{5, 1, 3},
			Message:      "invalid recipient address",
		}
		recordSpanError(span, err)
		telemetry.LoggerWithTrace(s.logger, ctx).Debug(
			"rejected smtp mta recipient",
			telemetry.AppendMailboxFields([]any{
				"reason", "invalid_recipient_syntax",
				"err", err,
			}, "recipient", to)...,
		)
		return rejectedErr
	}

	routeDomain := strings.ToLower(strings.TrimSpace(parsedRecipient.Domain))
	if s.forwardingSRS != nil && strings.EqualFold(routeDomain, s.forwardingDomain) {
		if strings.TrimSpace(s.mailFrom) != "" && strings.TrimSpace(s.mailFrom) != "<>" {
			commandReason = "srs_return_non_null_sender"
			return &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 7, 1}, Message: "SRS return messages require a null reverse path"}
		}
		if len(s.acceptedRecipients) > 0 {
			commandReason = "mixed_srs_return_recipients"
			return &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "SRS return recipients cannot be mixed with other recipients"}
		}
		tokenHash, validateErr := s.forwardingSRS.ValidateOpaque(to, time.Now().UTC())
		if validateErr != nil {
			commandReason = "invalid_srs_return_recipient"
			return &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 1, 1}, Message: "invalid or expired SRS return recipient"}
		}
		ref, lookupErr := s.routes.GetForwardingSRSRefByTokenHash(ctx, tokenHash)
		if lookupErr != nil {
			if errors.Is(lookupErr, pgx.ErrNoRows) {
				commandReason = "unknown_srs_return_recipient"
				return &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 1, 1}, Message: "invalid or expired SRS return recipient"}
			}
			commandReason = "srs_return_lookup_failed"
			recordSpanError(span, lookupErr)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to resolve SRS return recipient"}
		}
		if !strings.EqualFold(strings.TrimSpace(ref.SrsAddress), strings.TrimSpace(to)) {
			commandReason = "srs_return_address_mismatch"
			return &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 1, 1}, Message: "invalid or expired SRS return recipient"}
		}
		if _, parseErr := mailaddr.ParseEnvelope(ref.OriginalMailFrom); parseErr != nil {
			commandReason = "invalid_srs_return_target"
			recordSpanError(span, parseErr)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to resolve SRS return recipient"}
		}
		if err := s.checkTenantSuspension(ctx, ref.TenantID); err != nil {
			commandReason = "tenant_suspended"
			recordSpanError(span, err)
			return err
		}
		if err := s.checkRecipientLimit(); err != nil {
			commandReason = "recipient_limit_exceeded"
			recordSpanError(span, err)
			return err
		}
		if err := s.reserveAcceptedRecipient(ctx, ref.TenantID, ref.ListenerID); err != nil {
			commandReason = "rate_limited"
			recordSpanError(span, err)
			return smtpRateLimitCommandError(err)
		}
		recipientOptions := ravenserver.RcptOptions{}
		if opts != nil {
			recipientOptions = *opts
		}
		s.acceptedRecipients = append(s.acceptedRecipients, acceptedRecipient{
			address:   to,
			options:   recipientOptions,
			srsReturn: &ref,
		})
		s.startSPFPrefetch()
		commandReason = "srs_return_recipient"
		return nil
	}
	if s.hasSRSReturnRecipients() {
		commandReason = "mixed_srs_return_recipients"
		return &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "SRS return recipients cannot be mixed with other recipients"}
	}
	if feedbackToken := feedbacktoken.DeliveryTokenFromAddress(to); feedbackToken != "" {
		if s.hasNormalRecipients() {
			commandReason = "mixed_feedback_recipients"
			return &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "feedback recipients cannot be mixed with normal recipients"}
		}
		if ref, err := s.routes.GetFeedbackDeliveryRefByTokenHash(ctx, feedbacktoken.DeliveryTokenHash(feedbackToken)); err == nil {
			if !matchesFeedbackDeliveryAddress(to, ref.BounceAddress) {
				commandReason = "feedback_token_address_mismatch"
				return &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 1, 1}, Message: "invalid or expired feedback recipient"}
			}
			if err := s.checkRecipientLimit(); err != nil {
				commandReason = "recipient_limit_exceeded"
				recordSpanError(span, err)
				return err
			}
			recipientOptions := ravenserver.RcptOptions{}
			if opts != nil {
				recipientOptions = *opts
			}
			s.acceptedRecipients = append(s.acceptedRecipients, acceptedRecipient{
				address:       to,
				options:       recipientOptions,
				feedback:      true,
				feedbackToken: feedbackToken,
			})
			commandReason = "feedback_token_recipient"
			return nil
		}
	}
	if s.isConfiguredFeedbackRecipient(parsedRecipient.LocalPart, routeDomain) {
		if s.hasNormalRecipients() {
			commandReason = "mixed_feedback_recipients"
			return &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "feedback recipients cannot be mixed with normal recipients"}
		}
		if err := s.checkRecipientLimit(); err != nil {
			commandReason = "recipient_limit_exceeded"
			recordSpanError(span, err)
			return err
		}
		recipientOptions := ravenserver.RcptOptions{}
		if opts != nil {
			recipientOptions = *opts
		}
		s.acceptedRecipients = append(s.acceptedRecipients, acceptedRecipient{
			address:  to,
			options:  recipientOptions,
			feedback: true,
		})
		commandReason = "feedback_report_recipient"
		return nil
	}
	if s.hasFeedbackRecipients() {
		commandReason = "mixed_feedback_recipients"
		return &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "feedback recipients cannot be mixed with normal recipients"}
	}
	rejectUnservedRoute := func() error {
		if limitErr := s.applyRateLimit(ctx, []rateLimitBucket{sourceRateLimitBucket(s.limitCfg, s.sourceIP(), "invalid_recipient", 0)}); limitErr != nil {
			commandReason = "rate_limited_invalid_recipient"
			recordSpanError(span, limitErr)
			return smtpRateLimitCommandError(limitErr)
		}
		commandReason = "unknown_route_domain"
		rejectedErr := &ravenserver.SMTPError{
			Code:         550,
			EnhancedCode: ravenserver.EnhancedCode{5, 1, 1},
			Message:      "recipient domain not served here",
		}
		telemetry.LoggerWithTrace(s.logger, ctx).Debug(
			"rejected smtp mta recipient",
			telemetry.AppendMailboxFields([]any{
				"route_domain", routeDomain,
				"reason", "unknown_route_domain",
			}, "recipient", to)...,
		)
		return rejectedErr
	}
	route, err := s.routes.GetInboundRouteByDomain(ctx, routeDomain)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return rejectUnservedRoute()
		}

		commandReason = "route_lookup_failed"
		wrappedErr := fmt.Errorf("lookup inbound route for %q: %w", routeDomain, err)
		recordSpanError(span, wrappedErr)
		telemetry.LoggerWithTrace(s.logger, ctx).Error(
			"failed to resolve smtp mta route",
			telemetry.AppendMailboxFields([]any{
				"route_domain", routeDomain,
				"err", wrappedErr,
			}, "recipient", to)...,
		)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to resolve recipient route",
		}
	}

	if route.IsVerified == nil || !*route.IsVerified {
		return rejectUnservedRoute()
	}

	if err := s.checkTenantSuspension(ctx, route.TenantID); err != nil {
		commandReason = "tenant_suspended"
		recordSpanError(span, err)
		return err
	}

	if err := s.checkRecipientLimit(); err != nil {
		commandReason = "recipient_limit_exceeded"
		recordSpanError(span, err)
		return err
	}
	if err := s.reserveAcceptedRecipient(ctx, route.TenantID, route.MtaListenerID); err != nil {
		commandReason = "rate_limited"
		recordSpanError(span, err)
		return smtpRateLimitCommandError(err)
	}

	recipientOptions := ravenserver.RcptOptions{}
	if opts != nil {
		recipientOptions = *opts
	}
	s.acceptedRecipients = append(s.acceptedRecipients, acceptedRecipient{
		address: to,
		options: recipientOptions,
		route:   route,
	})
	s.startSPFPrefetch()

	span.SetAttributes(
		attribute.String("corbie.smtp.tenant_id", route.TenantID.String()),
		attribute.String("corbie.smtp.listener_id", route.MtaListenerID.String()),
		attribute.String("corbie.smtp.route_domain", route.DomainName),
	)
	telemetry.LoggerWithTrace(s.logger, ctx).Debug(
		"smtp recipient accepted",
		"route_domain", route.DomainName,
		"tenant_id", route.TenantID.String(),
		"listener_id", route.MtaListenerID.String(),
		"recipient_count", len(s.acceptedRecipients),
	)
	return nil
}

// Data implements the Data control-plane operation for the calling tenant.
func (s *session) Data(headers ravenserver.MessageHeaders, body io.Reader) (resultErr error) {
	transactionRef := uuid.NewString()
	s.transactionRef = transactionRef
	s.dataSuccessResponse = ""
	headerBytes := int64(len(headers))
	ctx, span := s.startSpan(
		"smtp.mta.data",
		attribute.String("corbie.smtp.mail_from", s.mailFrom),
		attribute.Int("corbie.smtp.recipient_count", len(s.acceptedRecipients)),
		attribute.Int64("corbie.smtp.header_bytes", headerBytes),
		attribute.String("corbie.smtp.transaction_ref", transactionRef),
	)
	dataLogger := telemetry.LoggerWithTrace(s.logger, ctx)
	failureLogger := dataLogger.With("support_ref", transactionRef)
	commandStartedAt := time.Now()
	commandReason := ""
	var failureCause error
	var failureFields []any
	var bodyBytes int64
	bodyBytesKnown := false
	defer func() {
		if mtaDataFailureNeedsSupportReference(resultErr, commandReason) {
			responseErr := resultErr
			resultErr = smtpErrorWithSupportReference(resultErr, transactionRef)
			span.SetAttributes(attribute.String("corbie.smtp.support_ref", transactionRef))
			if failureCause == nil {
				failureCause = responseErr
			}
			fields := s.dataFailureLogFields(commandReason, failureCause, headerBytes, bodyBytes, bodyBytesKnown)
			failureLogger.Error("smtp mta transaction failed", append(fields, failureFields...)...)
		}
		s.finishCommand(ctx, span, "DATA", commandStartedAt, resultErr, commandReason)
	}()

	if len(s.acceptedRecipients) == 0 {
		commandReason = "no_valid_recipients"
		smtpErr := &ravenserver.SMTPError{
			Code:         554,
			EnhancedCode: ravenserver.EnhancedCode{5, 5, 1},
			Message:      "no valid recipients accepted",
		}
		recordSpanError(span, smtpErr)
		return smtpErr
	}
	if s.evaluator == nil && !s.hasFeedbackRecipients() {
		commandReason = "evaluator_unavailable"
		wrappedErr := fmt.Errorf("smtp mta evaluator is nil")
		failureCause = wrappedErr
		recordSpanError(span, wrappedErr)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to evaluate recipient routing",
		}
	}
	dataLimitReservation, err := s.reserveDataAdmission(ctx)
	if err != nil {
		commandReason = "rate_limited"
		recordSpanError(span, err)
		return smtpRateLimitCommandError(err)
	}
	defer func() {
		if releaseErr := dataLimitReservation.Release(context.Background()); releaseErr != nil {
			dataLogger.Warn("failed to release smtp mta data rate limit reservation", "err", releaseErr)
		}
	}()

	parsedHeaders := mail.ParseHeaders(headers)
	sourceMessageID := normalizeMessageIDHeader(parsedHeaders.Get("Message-ID"))
	if sourceMessageID == "" {
		sourceMessageID = s.sessionID
	}
	if sourceMessageID != "" {
		span.SetAttributes(attribute.String("corbie.smtp.message_id", sourceMessageID))
	}
	if body == nil {
		body = strings.NewReader("")
	}
	if s.rateLimitsEnabled() && s.limitCfg.MaxMessageBytes > 0 && headerBytes > s.limitCfg.MaxMessageBytes {
		commandReason = "message_size_exceeded"
		smtpErr := smtpMessageTooLargeError()
		recordSpanError(span, smtpErr)
		return smtpErr
	}
	bodyReader := body
	bodyLimit := int64(0)
	if s.rateLimitsEnabled() && s.limitCfg.MaxMessageBytes > 0 {
		bodyLimit = s.limitCfg.MaxMessageBytes - headerBytes
		bodyReader = &io.LimitedReader{R: body, N: bodyLimit + 1}
	}
	acceptedAt := time.Now().UTC()
	bodyRelativePath := mtaBodyScratchRelativePath(s.sessionID, acceptedAt)
	bodyPath, bodyBytes, bodyHas8Bit, err := streamBodyToSpool(s.scratchRoot(), bodyRelativePath, bodyReader)
	if err != nil {
		commandReason = "body_spool_failed"
		failureCause = err
		recordSpanError(span, err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to spool message body",
		}
	}
	// A client may declare BODY=8BITMIME for a 7-bit body; only require the
	// extension downstream when the accepted body actually contains 8-bit bytes.
	s.bodyType = mailbody.EffectiveBodyType(s.bodyType, bodyHas8Bit)
	bodyBytesKnown = true
	defer os.Remove(bodyPath) //nolint:errcheck
	s.capacity.UseScratch(bodyBytes)
	defer s.capacity.FreeScratch(bodyBytes)
	if s.rateLimitsEnabled() && s.limitCfg.MaxMessageBytes > 0 && bodyBytes > bodyLimit {
		commandReason = "message_size_exceeded"
		smtpErr := smtpMessageTooLargeError()
		recordSpanError(span, smtpErr)
		return smtpErr
	}

	if !s.hasFeedbackRecipients() && !s.hasSRSReturnRecipients() {
		bodyFile, err := scratchfs.Open(s.scratchRoot(), bodyPath)
		if err != nil {
			commandReason = "body_open_failed"
			failureCause = err
			recordSpanError(span, err)
			return &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to open spooled message body",
			}
		}
		validateErr := mail.ValidateMIMEStream(parsedHeaders, bodyFile, mail.MIMEWalkOptions{})
		if closeErr := bodyFile.Close(); closeErr != nil && validateErr == nil {
			validateErr = fmt.Errorf("close spooled message body %q: %w", bodyPath, closeErr)
		}
		if validateErr != nil {
			failureCause = validateErr
			if !errors.Is(validateErr, io.EOF) {
				recordSpanError(span, validateErr)
			}
			commandReason = "body_validation_failed"
			if strings.HasPrefix(validateErr.Error(), "close spooled message body") {
				return &ravenserver.SMTPError{
					Code:         451,
					EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
					Message:      "unable to validate spooled message body",
				}
			}
			recordSpanError(span, validateErr)
			return &ravenserver.SMTPError{
				Code:         550,
				EnhancedCode: ravenserver.EnhancedCode{5, 6, 0},
				Message:      fmt.Sprintf("invalid message body: %v", validateErr),
			}
		}
	}
	messagePath, messageDigest, err := writeRawMessageToSpool(s.scratchRoot(), mtaMessageScratchRelativePath(s.sessionID, acceptedAt), headers, bodyPath)
	if err != nil {
		commandReason = "message_spool_failed"
		failureCause = err
		recordSpanError(span, err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to spool message",
		}
	}
	defer os.Remove(messagePath) //nolint:errcheck
	s.capacity.UseScratch(headerBytes + bodyBytes)
	defer s.capacity.FreeScratch(headerBytes + bodyBytes)
	rawMessage := fileMessageSource{root: s.scratchRoot(), path: messagePath}
	copies := newScratchCopies(s.scratchRoot(), s.sessionID, acceptedAt)
	copies.capacity = s.capacity
	defer copies.remove()
	if s.hasFeedbackRecipients() {
		messageLimitReservation, err := s.reserveMessageAndTasks(ctx, nil)
		if err != nil {
			commandReason = "rate_limited"
			recordSpanError(span, err)
			return smtpRateLimitCommandError(err)
		}
		defer func() {
			if releaseErr := messageLimitReservation.Release(context.Background()); releaseErr != nil {
				dataLogger.Warn("failed to release smtp mta feedback rate limit reservation", "err", releaseErr)
			}
		}()
		if err := s.publishRawFeedbackReport(ctx, messagePath, headerBytes+bodyBytes, acceptedAt, transactionRef); err != nil {
			commandReason = "feedback_publish_failed"
			failureCause = err
			recordSpanError(span, err)
			if errors.Is(err, errFeedbackReportTooLarge) {
				return &ravenserver.SMTPError{
					Code:         552,
					EnhancedCode: ravenserver.EnhancedCode{5, 3, 4},
					Message:      "feedback report too large",
				}
			}
			return &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to process feedback report",
			}
		}
		s.acceptedMessages++
		s.metrics.recordAcceptedMessage(ctx, headerBytes+bodyBytes, len(s.acceptedRecipients), 1)
		commandReason = "feedback_report_accepted"
		s.dataSuccessResponse = "message_ref=" + transactionRef
		span.SetAttributes(
			attribute.String("corbie.smtp.message_outcome", "accepted"),
			attribute.String("corbie.smtp.message_ref", transactionRef),
		)
		dataLogger.Debug("accepted smtp mta feedback report", "message_ref", transactionRef)
		return nil
	}
	// Verdict scans run alongside authentication; neither depends on the
	// other, so DATA waits for the slower one rather than their sum. SRS
	// returns publish without routing, so they are never scanned.
	var scans *recipientScans
	if !s.hasSRSReturnRecipients() {
		scans, err = s.startRecipientScans(ctx, rawMessage)
		if err != nil {
			commandReason = "recipient_context_resolution_failed"
			wrappedErr := fmt.Errorf("resolve recipient contexts: %w", err)
			failureCause = wrappedErr
			recordSpanError(span, wrappedErr)
			return &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to resolve recipient routing",
			}
		}
		defer scans.stop()
	}
	authResults := mailfacts.Auth{}
	if s.auth != nil {
		authCtx, authSpan := s.startSpanFromContext(ctx, "smtp.mta.verify_authentication", attribute.String("corbie.smtp.mail_from", s.mailFrom))
		authInput := s.authenticationInput()
		authInput.SPF = s.prefetchedSPF(authCtx, authInput)
		authResults = s.auth.Verify(authCtx, authInput, parsedHeaders, rawMessage)
		authSpan.SetAttributes(
			attribute.String("corbie.smtp.auth.spf_status", authResults.SPF.Status),
			attribute.String("corbie.smtp.auth.dkim_status", authResults.DKIM.Status),
			attribute.String("corbie.smtp.auth.dmarc_status", authResults.DMARC.Status),
			attribute.String("corbie.smtp.auth.arc_status", authResults.ARC.Status),
		)
		authSpan.End()
	}
	span.SetAttributes(
		attribute.Int64("corbie.smtp.body_bytes", bodyBytes),
		attribute.Int64("corbie.smtp.message_bytes", headerBytes+bodyBytes),
		attribute.String("corbie.smtp.auth.spf_status", authResults.SPF.Status),
		attribute.String("corbie.smtp.auth.dkim_status", authResults.DKIM.Status),
		attribute.String("corbie.smtp.auth.dmarc_status", authResults.DMARC.Status),
		attribute.String("corbie.smtp.auth.arc_status", authResults.ARC.Status),
	)
	authenticationResultsHeader := ""
	if s.auth != nil {
		authenticationResultsHeader = formatAuthenticationResultsHeader(s.domain, authResults)
	}
	forwardArcSealContext := newForwardArcSealContext(authResults)
	dsnAuthorization := authorizeInboundDSN(s.mailFrom, parsedHeaders, authResults)
	if s.hasSRSReturnRecipients() {
		if err := s.publishSRSReturns(ctx, copies, messagePath, parsedHeaders, acceptedAt, headerBytes+bodyBytes); err != nil {
			failureCause = err
			recordSpanError(span, err)
			if errors.Is(err, errRateLimited) {
				commandReason = "rate_limited"
				return smtpRateLimitCommandError(err)
			}
			commandReason = "srs_return_publish_failed"
			return &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to process SRS return",
			}
		}
		commandReason = "srs_return_accepted"
		s.dataSuccessResponse = "support_ref=" + transactionRef
		span.SetAttributes(attribute.String("corbie.smtp.message_outcome", "accepted"))
		failureLogger.Info("accepted smtp mta SRS return",
			"reason", commandReason,
			"outcome", "accepted",
			"header_bytes", headerBytes,
			"body_bytes", bodyBytes,
			"message_bytes", headerBytes+bodyBytes,
			"recipient_count", len(s.acceptedRecipients),
		)
		return nil
	}

	contexts, err := s.resolveRecipientContexts(ctx, authResults, scans, parsedHeaders, messageFacts{
		ref: transactionRef, headerBytes: headerBytes, bodyBytes: bodyBytes, has8Bit: bodyHas8Bit,
		receivedAt: acceptedAt, bodyPath: bodyPath, content: mailfacts.ContentFromFile(parsedHeaders, func() (io.ReadCloser, error) {
			return scratchfs.Open(s.scratchRoot(), bodyRelativePath)
		}),
	})
	if err != nil {
		commandReason = "recipient_context_resolution_failed"
		wrappedErr := fmt.Errorf("resolve recipient contexts: %w", err)
		failureCause = wrappedErr
		recordSpanError(span, wrappedErr)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to resolve recipient routing",
		}
	}
	// A deferral keeps the whole transaction queued at the sender: SMTP has no
	// per-recipient answer after DATA, and nothing has been published yet, so
	// a retry cannot duplicate any side effect.
	for _, recipientContext := range contexts {
		if recipientContext.decision.TerminalAction == actionDefer {
			commandReason = "routing_defer"
			recordSpanError(span, recipientContext.decision.SMTPResponse)
			s.reportScriptFaults(ctx, contexts, transactionRef, acceptedAt)
			return recipientContext.decision.SMTPResponse
		}
	}
	rejectCount := 0
	for _, recipientContext := range contexts {
		if recipientContext.decision.TerminalAction == actionReject {
			rejectCount++
		}
	}
	if rejectCount == len(contexts) && rejectCount > 0 {
		if err := s.persistRejectOutcomes(ctx, contexts, transactionRef, messagePath, "smtp_rejected"); err != nil {
			commandReason = "reject_audit_failed"
			failureCause = err
			recordSpanError(span, err)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to record routing outcome"}
		}
		commandReason = "routing_reject"
		return contexts[0].decision.SMTPResponse
	}

	// The acceptance hash identifies the message copy clients can retrieve, so
	// it must cover the same Authentication-Results prefix the task spools get.
	// Compute it before any durable reject outcome so a spool read failure
	// cannot produce a retryable 451 after those writes.
	acceptedEMLSHA256 := messageDigest
	if authenticationResultsHeader != "" {
		var digestErr error
		acceptedEMLSHA256, digestErr = digestFileWithPrefix(s.scratchRoot(), messagePath, []byte(authenticationResultsHeader))
		if digestErr != nil {
			commandReason = "message_digest_failed"
			failureCause = digestErr
			recordSpanError(span, digestErr)
			return &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to process message",
			}
		}
	}

	if rejectCount > 0 {
		if err := s.persistRejectOutcomes(ctx, contexts, transactionRef, messagePath, "mixed_suppressed"); err != nil {
			commandReason = "reject_audit_failed"
			failureCause = err
			recordSpanError(span, err)
			return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to record routing outcome"}
		}
	}

	suppressedContexts := 0
	relayTaskCount := 0
	autoReplyTaskCount := 0
	forwardTaskCount := 0
	s3TaskCount := 0
	taskCountsByListener := make(map[uuid.UUID]int)
	egressTasks := make([]egressPublishTask, 0, len(contexts)*2)
	notificationInputs := make([]mtaTaskInput, 0, len(contexts))
	autoReplyReservations := make([]pendingRateLimitReservation, 0, len(contexts))
	defer func() {
		for _, reservation := range autoReplyReservations {
			if reservation == nil {
				continue
			}
			if releaseErr := reservation.Release(context.Background()); releaseErr != nil {
				dataLogger.Warn("failed to release pending auto reply rate limit reservation", "err", releaseErr)
			}
		}
	}()
	for _, recipientContext := range contexts {
		span.SetAttributes(recipientContext.decision.traceAttributes()...)
		outcome, err := recipientContext.decision.outcome(len(contexts))
		if err != nil {
			commandReason = "routing_action_not_implemented"
			wrappedErr := fmt.Errorf("routing action %q: %w", recipientContext.decision.TerminalAction, err)
			failureCause = wrappedErr
			failureFields = mtaRecipientFailureFields(recipientContext, "routing_terminal_action", recipientContext.decision.TerminalAction)
			recordSpanError(span, wrappedErr)
			return &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "smtp mta routing action not implemented",
			}
		}
		s.metrics.recordContextOutcome(ctx, outcome.disposition, recipientContext.decision.TerminalAction, recipientContext.decision.UsedListenerDefault)
		if outcome.smtpError != nil {
			commandReason = "routing_reject"
			recordSpanError(span, outcome.smtpError)
			return outcome.smtpError
		}

		effectiveRecipient := recipientContext.recipient
		if recipientAddress := strings.TrimSpace(recipientContext.decision.RecipientAddress); recipientAddress != "" {
			effectiveRecipient.address = recipientAddress
		}

		terminalActionType, terminalActionErr := terminalActionTypeForDecision(recipientContext.decision)
		acceptedTaskID := ""
		if terminalActionErr == nil {
			notificationInput := mtaTaskInput{
				acceptedAt: acceptedAt, scratchDir: s.scratchRoot(),
				sessionID: s.sessionID, sourceMessageID: sourceMessageID, transactionRef: transactionRef,
				messagePath: messagePath, originalHeaders: parsedHeaders, arcSealContext: forwardArcSealContext,
				authenticationResultsHeader: authenticationResultsHeader,
				mailFrom:                    s.mailFrom, recipient: effectiveRecipient, listener: recipientContext.listener,
				bodyType:     s.bodyType,
				requiresUTF8: smtputf8.Requires(s.mailFrom, []string{effectiveRecipient.address}, parsedHeaders.ToRaw()),
				requireTLS:   s.requireTLS, deliveryBy: s.deliveryBy, dsnReturn: s.dsnReturn,
				dsnEnvelopeID: s.dsnEnvelopeID, dsnAuthorization: dsnAuthorization,
				routingDecision: recipientContext.decision, terminalAction: terminalActionType,
				verdicts: recipientContext.verdicts, copies: copies,
			}
			// The accepted event is published under the webhook-channel task ID, so
			// every egress task for this context carries it as the correlation ID
			// that joins an attempt back to the acceptance.
			acceptedTaskID = notificationInput.acceptedEventTaskID()
			notificationInput.acceptedTaskID = acceptedTaskID
			notificationInputs = append(notificationInputs, notificationInput)
			if s.notifications.Builder != nil {
				// The accepted event links to this context's copy, so it is stored even when no
				// task carries it.
				prepared, err := notificationInput.prepareCopy()
				if err != nil {
					commandReason = "message_copy_failed"
					failureCause = err
					failureFields = mtaRecipientFailureFields(recipientContext)
					recordSpanError(span, err)
					return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to process message"}
				}
				prepared.linked = true
			}
		}
		if outcome.disposition != "suppressed" {
			if terminalActionErr != nil {
				commandReason = "terminal_action_resolution_failed"
				failureCause = terminalActionErr
				failureFields = mtaRecipientFailureFields(recipientContext)
				recordSpanError(span, terminalActionErr)
				return &ravenserver.SMTPError{
					Code:         451,
					EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
					Message:      "unable to queue message tasks",
				}
			}

			sideEffectTasks, buildErr := buildMTASideEffectTasks(mtaTaskInput{
				acceptedAt:                  acceptedAt,
				scratchDir:                  s.scratchRoot(),
				sessionID:                   s.sessionID,
				sourceMessageID:             sourceMessageID,
				transactionRef:              transactionRef,
				messagePath:                 messagePath,
				originalHeaders:             parsedHeaders,
				arcSealContext:              forwardArcSealContext,
				authenticationResultsHeader: authenticationResultsHeader,
				mailFrom:                    s.mailFrom,
				recipient:                   effectiveRecipient,
				listener:                    recipientContext.listener,
				bodyType:                    s.bodyType,
				requiresUTF8:                smtputf8.Requires(s.mailFrom, []string{effectiveRecipient.address}, parsedHeaders.ToRaw()),
				requireTLS:                  s.requireTLS,
				deliveryBy:                  s.deliveryBy,
				dsnReturn:                   s.dsnReturn,
				dsnEnvelopeID:               s.dsnEnvelopeID,
				dsnAuthorization:            dsnAuthorization,
				routingDecision:             recipientContext.decision,
				terminalAction:              terminalActionType,
				verdicts:                    recipientContext.verdicts,
				acceptedTaskID:              acceptedTaskID,
				copies:                      copies,
			}, recipientContext.decision.SideEffects)
			if buildErr != nil {
				commandReason = "side_effect_build_failed"
				failureCause = buildErr
				failureFields = mtaRecipientFailureFields(recipientContext)
				recordSpanError(span, buildErr)
				return &ravenserver.SMTPError{
					Code:         451,
					EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
					Message:      queueFailureMessage(forwardTaskCount+s3TaskCount, relayTaskCount, autoReplyTaskCount, true),
				}
			}
			for _, task := range sideEffectTasks {
				switch {
				case task.smtpDelivery != nil && task.smtpDelivery.terminalActionType == events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD:
					forwardTaskCount++
				case task.subject == s3EgressSubject:
					s3TaskCount++
				}
			}
			egressTasks = append(egressTasks, sideEffectTasks...)
			taskCountsByListener[recipientContext.listener.ID] += len(sideEffectTasks)
		}
		if outcome.disposition == "dropped" || outcome.disposition == "suppressed" {
			suppressedContexts++
			continue
		}
		if outcome.autoReply {
			taskResult, buildErr := buildAutoReplyPublishTask(ctx, s.routes, mtaTaskInput{
				acceptedAt:      acceptedAt,
				scratchDir:      s.scratchRoot(),
				sessionID:       s.sessionID,
				sourceMessageID: sourceMessageID,
				transactionRef:  transactionRef,
				mailFrom:        s.mailFrom,
				recipient:       recipientContext.recipient,
				listener:        recipientContext.listener,
				routingDecision: recipientContext.decision,
				terminalAction:  events.TerminalActionType_TERMINAL_ACTION_TYPE_AUTO_REPLY,
				acceptedTaskID:  acceptedTaskID,
				copies:          copies,
			}, parsedHeaders, s.mailFrom, recipientContext.recipient)
			if buildErr != nil {
				commandReason = "auto_reply_build_failed"
				failureCause = buildErr
				failureFields = mtaRecipientFailureFields(recipientContext)
				recordSpanError(span, buildErr)
				return &ravenserver.SMTPError{
					Code:         451,
					EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
					Message:      "unable to queue auto reply",
				}
			}
			if taskResult.suppressionReason != "" {
				suppressedContexts++
				s.metrics.recordAutoReplySuppression(ctx, taskResult.suppressionReason)
				dataLogger.Debug(
					"suppressed smtp auto reply",
					"listener_id", recipientContext.listener.ID.String(),
					"reason", taskResult.suppressionReason,
					"recipient_hash", telemetry.HashLogValue(recipientContext.recipient.address),
					"recipient_domain", telemetry.MailboxDomain(recipientContext.recipient.address),
				)
				continue
			}
			autoReplyReservation, limitErr := s.reserveAutoReplyRateLimit(ctx, recipientContext.recipient.route.TenantID, taskResult)
			if limitErr != nil {
				copies.discard(taskResult.task.message.GetPayload().GetSpoolKey())
				if errors.Is(limitErr, errRateLimited) {
					suppressedContexts++
					s.metrics.recordAutoReplySuppression(ctx, "rate_limited")
					dataLogger.Debug(
						"suppressed smtp auto reply",
						"listener_id", recipientContext.listener.ID.String(),
						"reason", "rate_limited",
						"recipient_hash", telemetry.HashLogValue(recipientContext.recipient.address),
						"recipient_domain", telemetry.MailboxDomain(recipientContext.recipient.address),
					)
					continue
				}
				commandReason = "auto_reply_rate_limit_failed"
				failureCause = limitErr
				failureFields = mtaRecipientFailureFields(recipientContext)
				recordSpanError(span, limitErr)
				return &ravenserver.SMTPError{
					Code:         451,
					EnhancedCode: ravenserver.EnhancedCode{4, 7, 0},
					Message:      "unable to apply auto reply policy",
				}
			}
			if autoReplyReservation != nil {
				autoReplyReservations = append(autoReplyReservations, autoReplyReservation)
			}
			egressTasks = append(egressTasks, taskResult.task)
			taskCountsByListener[recipientContext.listener.ID]++
			autoReplyTaskCount++
			continue
		}
		if outcome.smtpDelivery != nil {
			task, buildErr := buildSMTPRelayTask(mtaSMTPRelayTaskInput{
				acceptedAt:                  acceptedAt,
				scratchDir:                  s.scratchRoot(),
				sessionID:                   s.sessionID,
				sourceMessageID:             sourceMessageID,
				transactionRef:              transactionRef,
				messagePath:                 messagePath,
				originalHeaders:             parsedHeaders,
				arcSealContext:              forwardArcSealContext,
				authenticationResultsHeader: authenticationResultsHeader,
				mailFrom:                    s.mailFrom,
				recipient:                   effectiveRecipient,
				listener:                    recipientContext.listener,
				bodyType:                    s.bodyType,
				requiresUTF8:                smtputf8.Requires(s.mailFrom, []string{effectiveRecipient.address}, parsedHeaders.ToRaw()),
				requireTLS:                  s.requireTLS,
				deliveryBy:                  s.deliveryBy,
				dsnReturn:                   s.dsnReturn,
				dsnEnvelopeID:               s.dsnEnvelopeID,
				dsnAuthorization:            dsnAuthorization,
				routingDecision:             recipientContext.decision,
				terminalAction:              events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
				acceptedTaskID:              acceptedTaskID,
				copies:                      copies,
				delivery:                    outcome.smtpDelivery,
			})
			if buildErr != nil {
				commandReason = "smtp_relay_task_build_failed"
				failureCause = buildErr
				failureFields = mtaRecipientFailureFields(recipientContext)
				recordSpanError(span, buildErr)
				return &ravenserver.SMTPError{
					Code:         451,
					EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
					Message:      "unable to queue message for relay",
				}
			}
			egressTasks = append(egressTasks, newSMTPPublishTask(task, outcome.smtpDelivery, recipientContext.listener.StreamType))
			taskCountsByListener[recipientContext.listener.ID]++
			relayTaskCount++
		}
	}
	egressTasks, withheldTasks, err := s.withholdOutbound(ctx, egressTasks)
	if err != nil {
		commandReason = "tenant_hold_check_failed"
		failureCause = err
		recordSpanError(span, err)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to verify tenant state"}
	}
	messageLimitReservation, err := s.reserveMessageAndTasks(ctx, taskCountsByListener)
	if err != nil {
		commandReason = "rate_limited"
		recordSpanError(span, err)
		return smtpRateLimitCommandError(err)
	}
	defer func() {
		if releaseErr := messageLimitReservation.Release(context.Background()); releaseErr != nil {
			dataLogger.Warn("failed to release smtp mta message rate limit reservation", "err", releaseErr)
		}
	}()
	publishedTasks, err := acceptEgressTasks(ctx, s.acceptor, copies, egressTasks, transactionRef)
	if err != nil {
		commandReason = "task_publish_failed"
		failureCause = err
		failureFields = []any{
			"task_count", len(egressTasks),
			"published_task_count", publishedTasks,
			"relay_task_count", relayTaskCount,
			"auto_reply_task_count", autoReplyTaskCount,
			"forward_task_count", forwardTaskCount,
			"s3_task_count", s3TaskCount,
			"spool_cleanup", "skipped_after_publish_attempt",
		}
		recordSpanError(span, err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      queueFailureMessage(forwardTaskCount+s3TaskCount, relayTaskCount, autoReplyTaskCount, false),
		}
	}
	if err := recordWithheld(ctx, s.publisher, withheldTasks, acceptedAt); err != nil {
		commandReason = "withheld_task_record_failed"
		failureCause = err
		recordSpanError(span, err)
		return &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to record accepted message"}
	}
	for _, reservation := range autoReplyReservations {
		if reservation == nil {
			continue
		}
		if commitErr := reservation.Commit(ctx); commitErr != nil {
			dataLogger.Warn("failed to commit auto reply rate limit reservation after publish", "err", commitErr)
		}
	}

	messageBytes := headerBytes + bodyBytes
	acceptanceInputs := make([]mailledger.AcceptanceInput, 0, len(contexts))
	seenAcceptanceContexts := make(map[string]struct{}, len(contexts))
	for _, recipientContext := range contexts {
		if recipientContext.decision.TerminalAction == actionReject {
			continue
		}
		streamType := toEgressMailStreamType(recipientContext.listener.StreamType)
		key := strings.Join([]string{
			recipientContext.recipient.route.TenantID.String(),
			recipientContext.listener.ID.String(),
			streamType.String(),
		}, "\x00")
		if _, exists := seenAcceptanceContexts[key]; exists {
			continue
		}
		seenAcceptanceContexts[key] = struct{}{}
		var scanUnits uint64
		if recipientContext.rspamdScanned {
			scanUnits = 1
		}
		acceptanceInputs = append(acceptanceInputs, mailledger.AcceptanceInput{
			EventType:         events.MailEventType_MAIL_EVENT_TYPE_MESSAGE_MTA_ACCEPTED,
			SourceService:     mailledger.SourceSMTPMTA,
			TenantID:          recipientContext.recipient.route.TenantID.String(),
			ListenerID:        recipientContext.listener.ID.String(),
			Direction:         events.MailDirection_MAIL_DIRECTION_INBOUND,
			StreamType:        streamType,
			TransactionRef:    transactionRef,
			Sender:            s.mailFrom,
			SizeBytes:         uint64(messageBytes), // #nosec G115 -- byte count just written is non-negative
			OccurredAt:        acceptedAt,
			AcceptedEMLSHA256: acceptedEMLSHA256[:],
			RspamdScanUnits:   scanUnits,
		})
	}
	if err := mailledger.PublishAcceptanceBatchRequired(ctx, s.publisher, transactionRef, acceptanceInputs); err != nil {
		commandReason = "acceptance_publish_failed"
		failureCause = err
		recordSpanError(span, err)
		return &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to record accepted message",
		}
	}
	s.publishAcceptanceNotifications(ctx, notificationInputs, acceptedAt)
	s.dataSuccessResponse = "message_ref=" + transactionRef
	s.metrics.recordAcceptedMessage(ctx, messageBytes, len(s.acceptedRecipients), len(contexts))
	s.metrics.recordEgressTaskCount(ctx, "relay", relayTaskCount)
	s.metrics.recordEgressTaskCount(ctx, "auto_reply", autoReplyTaskCount)
	s.metrics.recordEgressTaskCount(ctx, "forward", forwardTaskCount)
	s.metrics.recordEgressTaskCount(ctx, "s3", s3TaskCount)
	s.acceptedMessages++
	span.SetAttributes(
		attribute.String("corbie.smtp.message_outcome", "accepted"),
		attribute.String("corbie.smtp.message_ref", transactionRef),
	)
	span.SetAttributes(
		attribute.Int("corbie.smtp.context_count", len(contexts)),
		attribute.Int("corbie.smtp.egress_task_count", len(egressTasks)),
		attribute.Int("corbie.smtp.relay_task_count", relayTaskCount),
		attribute.Int("corbie.smtp.auto_reply_task_count", autoReplyTaskCount),
		attribute.Int("corbie.smtp.forward_task_count", forwardTaskCount),
		attribute.Int("corbie.smtp.s3_task_count", s3TaskCount),
		attribute.Int("corbie.smtp.suppressed_context_count", suppressedContexts),
	)
	if s.span != nil {
		s.span.AddEvent("smtp mta message accepted", trace.WithAttributes(
			attribute.Int64("corbie.smtp.header_bytes", headerBytes),
			attribute.Int64("corbie.smtp.body_bytes", bodyBytes),
			attribute.Int64("corbie.smtp.message_bytes", messageBytes),
			attribute.Int("corbie.smtp.recipient_count", len(s.acceptedRecipients)),
			attribute.Int("corbie.smtp.context_count", len(contexts)),
			attribute.Int("corbie.smtp.egress_task_count", len(egressTasks)),
			attribute.Int("corbie.smtp.suppressed_context_count", suppressedContexts),
		))
	}
	logFields := telemetry.AppendMailboxFields([]any{
		"message_ref", transactionRef,
		"recipient_count", len(s.acceptedRecipients),
		"context_count", len(contexts),
		"egress_task_count", len(egressTasks),
		"relay_task_count", relayTaskCount,
		"auto_reply_task_count", autoReplyTaskCount,
		"forward_task_count", forwardTaskCount,
		"s3_task_count", s3TaskCount,
		"suppressed_context_count", suppressedContexts,
		"header_bytes", headerBytes,
		"body_bytes", bodyBytes,
		"message_bytes", messageBytes,
	}, "mail_from", s.mailFrom)
	dataLogger.Debug(
		"accepted smtp mta message",
		logFields...,
	)
	return nil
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
			tenantID = uuid.Nil
		}
		if listenerID != recipientListenerID {
			listenerID = uuid.Nil
		}
	}
	if tenantID != uuid.Nil {
		fields = append(fields, "tenant_id", tenantID.String())
	}
	if listenerID != uuid.Nil {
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

func (s *session) resolveRecipientContexts(ctx context.Context, auth mailfacts.Auth, scans *recipientScans, parsedHeaders mail.Headers, message messageFacts) ([]recipientContext, error) {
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
		facts, err := s.recipientFacts(ctx, p.recipient, p.listener, parsedHeaders, auth, p.scan.verdicts, message)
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
	// Recipients on one listener run the same revision; identical mx.http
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
func (s *session) recipientFacts(ctx context.Context, recipient acceptedRecipient, listener db.Listener, headers mail.Headers, auth mailfacts.Auth, verdicts mailfacts.Verdicts, message messageFacts) (*mailfacts.Facts, error) {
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
		MailFrom: s.mailFrom, RcptTo: []string{recipient.address}, Rcpt: recipient.address,
		RouteDomain:    strings.ToLower(strings.TrimSpace(recipient.route.DomainName)),
		RouteLocalPart: localPart,
		Headers:        headers,
		Auth:           &auth,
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
	if s.tenantState == nil || tenantID == uuid.Nil {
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
	commandDuration       otelmetric.Int64Histogram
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

	commandDuration, err := meter.Int64Histogram(
		metricCommandDuration,
		otelmetric.WithDescription("SMTP MTA command durations in milliseconds."),
		otelmetric.WithUnit("ms"),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create command duration histogram: %w", err)
	}

	acceptedMessages, err := meter.Int64Counter(
		metricAcceptedMessages,
		otelmetric.WithDescription("Count of accepted SMTP MTA messages."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create accepted messages counter: %w", err)
	}

	acceptedMessageSize, err := meter.Int64Histogram(
		metricAcceptedMsgSize,
		otelmetric.WithDescription("Accepted SMTP MTA message sizes in bytes."),
		otelmetric.WithUnit("By"),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create accepted message size histogram: %w", err)
	}

	recipientCount, err := meter.Int64Histogram(
		metricRecipientCount,
		otelmetric.WithDescription("Recipient counts for accepted SMTP MTA messages."),
		otelmetric.WithUnit("{recipient}"),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create recipient count histogram: %w", err)
	}

	contextCount, err := meter.Int64Histogram(
		metricContextCount,
		otelmetric.WithDescription("Recipient routing context counts for accepted SMTP MTA messages."),
		otelmetric.WithUnit("{context}"),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create context count histogram: %w", err)
	}

	egressTasks, err := meter.Int64Counter(
		metricEgressTasks,
		otelmetric.WithDescription("Total SMTP MTA egress tasks published by task type."),
		otelmetric.WithUnit("{task}"),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create egress task counter: %w", err)
	}

	contextOutcomes, err := meter.Int64Counter(
		metricContextOutcomes,
		otelmetric.WithDescription("Count of SMTP MTA routing context outcomes by disposition and terminal action."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create routing context outcomes counter: %w", err)
	}

	rspamdScans, err := meter.Int64Counter(
		metricRspamdScans,
		otelmetric.WithDescription("Count of SMTP MTA Rspamd scan outcomes and entitlement skips."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create rspamd scan counter: %w", err)
	}

	autoReplySuppressions, err := meter.Int64Counter(
		metricAutoReplySuppressions,
		otelmetric.WithDescription("Count of suppressed SMTP MTA auto-replies by reason."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create auto-reply suppression counter: %w", err)
	}

	return metrics{
		activeSessions:        activeSessions,
		commandTotal:          commandTotal,
		commandDuration:       commandDuration,
		acceptedMessages:      acceptedMessages,
		acceptedMessageSize:   acceptedMessageSize,
		recipientCount:        recipientCount,
		contextCount:          contextCount,
		egressTasks:           egressTasks,
		contextOutcomes:       contextOutcomes,
		rspamdScans:           rspamdScans,
		autoReplySuppressions: autoReplySuppressions,
	}, nil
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
		m.commandDuration.Record(ctx, duration.Milliseconds(), otelmetric.WithAttributes(attrs...))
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
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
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
