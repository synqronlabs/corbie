package submission

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strings"
	"sync"
	"time"

	"corbie.sh/accept"
	routingruntime "corbie.sh/routing/runtime"

	"github.com/google/uuid"
	"github.com/hashicorp/golang-lru/v2/expirable"
	ravenio "github.com/synqronlabs/raven/io"
	"github.com/synqronlabs/raven/mail"
	"github.com/synqronlabs/raven/sasl"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/credentials"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/mailaddr"
	"corbie.sh/mail/mailbody"
	mailnotify "corbie.sh/notify"
	"corbie.sh/routing/actionvalidation"
	"corbie.sh/scratchfs"
	db "corbie.sh/store/postgres/gen"
	dbclone "corbie.sh/store/postgres/rowclone"
	"corbie.sh/telemetry"
	"corbie.sh/tlsreload"
)

const (
	instrumentationName     = "github.com/synqronlabs/mxraven/internal/services/smtp-submission"
	listenerType            = "submission"
	deliveryByMinSeconds    = 300
	maxSubmissionRecipients = 100
	metricActiveSessions    = "corbie.smtp_submission.active_sessions"
	metricCommandTotal      = "corbie.smtp_submission.command_total"
	metricCommandDuration   = "corbie.smtp_submission.command_duration"
	metricAuthFailures      = "corbie.smtp_submission.auth_failures_total"
	metricAcceptedMessages  = "corbie.smtp_submission.accepted_messages_total"
	metricAcceptedMsgSize   = "corbie.smtp_submission.accepted_message_size"
	metricRecipientCount    = "corbie.smtp_submission.recipient_count"
	metricEgressTasks       = "corbie.smtp_submission.egress_tasks_total"
	metricMessageOutcomes   = "corbie.smtp_submission.message_outcomes_total"
)

var (
	errInvalidCredentials   = errors.New("invalid credentials")
	errAmbiguousCredentials = errors.New("ambiguous credentials")
)

// Service hosts the Raven-backed SMTP submission listener.
type Service struct {
	logger             *slog.Logger
	server             *ravenserver.Server
	addr               string
	domain             string
	sourceAbuse        *sourceAbuseControls
	reputationThrottle *reputationThrottle
	tlsReloader        *tlsreload.Reloader
}

// scratchSpace is the pod's scratch volume, and what it has room for.
type scratchSpace struct {
	dir      string
	capacity *accept.Capacity
}

// podBusyReply answers a session the pod has no room for 421, so the client tries again later,
// perhaps at another pod.
func podBusyReply(err error) error {
	if !errors.Is(err, accept.ErrBusy) {
		return err
	}
	return &ravenserver.SMTPError{
		Code:         421,
		EnhancedCode: ravenserver.EnhancedCode{4, 3, 2},
		Message:      "too busy, try again later",
	}
}

// Acceptance is what submission accepts messages with: the accept path's resolved settings, secrets
// included, and the Acceptor built from them.
type Acceptance struct {
	Config   config.Accept
	Acceptor *accept.Acceptor
}

// New constructs the STARTTLS submission service, which authenticates callers against
// workspace-scoped listener credentials in the primary database. scripts evaluates listener routing scripts;
// without it every message defers with 451.
func New(ctx context.Context, logger *slog.Logger, boot *config.Bootstrap, secretProvider config.SecretProvider, queries db.Querier, messageClient *messaging.Client, listenerCfg config.SMTPSubmission, acceptance Acceptance, scripts *routingruntime.Runtime, notificationOptions ...mailnotify.ProducerOptions) (*Service, error) {
	if boot == nil {
		return nil, fmt.Errorf("smtp submission: bootstrap config is nil")
	}
	if secretProvider == nil {
		return nil, fmt.Errorf("smtp submission: secret provider is nil")
	}
	if queries == nil {
		return nil, fmt.Errorf("smtp submission: database queries are nil")
	}
	if messageClient == nil {
		return nil, fmt.Errorf("smtp submission: messaging client is nil")
	}
	if acceptance.Acceptor == nil {
		return nil, fmt.Errorf("smtp submission: acceptor is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("component", "smtp_submission")

	cachedQueries := newCachedSubmissionStore(queries)
	auth := newAuthVerifier(cachedQueries)
	tracer := otel.Tracer(instrumentationName)
	resolvedListenerCfg, err := config.ResolveSMTPSubmission(listenerCfg)
	if err != nil {
		return nil, fmt.Errorf("smtp submission: listener config: %w", err)
	}
	sourceAbuse, err := newSourceAbuseControlsFromConfig(ctx, resolvedListenerCfg.SourceAbuse)
	if err != nil {
		return nil, fmt.Errorf("smtp submission: source abuse controls: %w", err)
	}
	reputationThrottle, err := newReputationThrottleFromConfig(ctx, resolvedListenerCfg.ReputationThrottle, cachedQueries)
	if err != nil {
		sourceAbuse.Close()
		return nil, err
	}

	tlsReloader, err := tlsreload.New(ctx, tlsreload.Options{
		Hostname:        resolvedListenerCfg.Domain,
		RefreshInterval: time.Duration(resolvedListenerCfg.TLS.RefreshIntervalSeconds) * time.Second,
		LoadSecret: func(ctx context.Context) (map[string]any, error) {
			secretData, err := config.ReadTLSSecret(ctx, secretProvider, "smtp-submission", resolvedListenerCfg.TLS.SecretPath)
			if err != nil {
				return nil, fmt.Errorf("read tls secret %q: %w", resolvedListenerCfg.TLS.SecretPath, err)
			}
			return secretData, nil
		},
		Logger: logger.With("component", "tls_certificate"),
		Tracer: tracer,
	})
	if err != nil {
		sourceAbuse.Close()
		if reputationThrottle != nil {
			reputationThrottle.Close()
		}
		return nil, fmt.Errorf("smtp submission: tls config: %w", err)
	}

	acceptCfg, err := config.ResolveAccept(acceptance.Config)
	if err != nil {
		tlsReloader.Close()
		sourceAbuse.Close()
		if reputationThrottle != nil {
			reputationThrottle.Close()
		}
		return nil, fmt.Errorf("smtp submission: accept config: %w", err)
	}

	service, err := newService(
		logger,
		resolvedListenerCfg,
		tlsReloader.TLSConfig(),
		auth,
		scratchSpace{dir: acceptCfg.Scratch.Dir, capacity: accept.NewCapacity(acceptCfg.MaxSessions, acceptCfg.Scratch.MaxBytes)},
		cachedQueries,
		newEgressTaskPublisher(messageClient, cachedQueries, acceptance.Acceptor),
		sourceAbuse,
		reputationThrottle,
		tracer,
		scriptRouterOrNil(scripts),
		firstNotificationOptions(notificationOptions),
	)
	if err != nil {
		tlsReloader.Close()
		sourceAbuse.Close()
		if reputationThrottle != nil {
			reputationThrottle.Close()
		}
		return nil, err
	}
	service.tlsReloader = tlsReloader
	tlsReloader.Start(ctx)
	return service, nil
}

// scriptRouterOrNil keeps a nil runtime a nil interface, so the DATA path
// defers instead of calling a nil evaluator.
func scriptRouterOrNil(runtime *routingruntime.Runtime) scriptRouter {
	if runtime == nil {
		return nil
	}
	return runtime
}

func newService(
	logger *slog.Logger,
	listenerCfg config.SMTPSubmission,
	tlsConfig *tls.Config,
	auth authVerifier,
	scratch scratchSpace,
	rules ruleStore,
	egressPublisher *egressTaskPublisher,
	sourceAbuse *sourceAbuseControls,
	reputationThrottle *reputationThrottle,
	tracer trace.Tracer,
	scripts scriptRouter,
	notificationOptions ...mailnotify.ProducerOptions,
) (*Service, error) {
	if auth == nil {
		return nil, fmt.Errorf("smtp submission: auth verifier is nil")
	}
	if rules == nil {
		return nil, fmt.Errorf("smtp submission: rule store is nil")
	}
	if egressPublisher == nil {
		return nil, fmt.Errorf("smtp submission: egress publisher is nil")
	}
	if tlsConfig == nil {
		return nil, fmt.Errorf("smtp submission: tls config is nil")
	}
	if logger == nil {
		logger = slog.Default()
	}
	if tracer == nil {
		tracer = otel.Tracer(instrumentationName)
	}

	resolvedScratchDir, err := ensureScratchRoot(scratch.dir)
	if err != nil {
		return nil, fmt.Errorf("smtp submission: scratch directory: %w", err)
	}

	resolvedCfg, err := config.ResolveSMTPSubmission(listenerCfg)
	if err != nil {
		return nil, fmt.Errorf("smtp submission: listener config: %w", err)
	}

	metrics, err := newMetrics(otel.Meter(instrumentationName))
	if err != nil {
		return nil, fmt.Errorf("smtp submission: metrics: %w", err)
	}
	abuseControls, _ := rules.(abuseControlStore)
	tenantState, _ := rules.(tenantSuspensionStore)

	b := &backend{
		logger:             logger,
		tracer:             tracer,
		domain:             resolvedCfg.Domain,
		auth:               auth,
		scratchDir:         resolvedScratchDir,
		capacity:           scratch.capacity,
		rules:              rules,
		evaluator:          scripts,
		metrics:            metrics,
		egressPublisher:    egressPublisher,
		notifications:      firstNotificationOptions(notificationOptions),
		sourceAbuse:        sourceAbuse,
		reputationThrottle: reputationThrottle,
		abuseControls:      abuseControls,
		tenantState:        tenantState,
		connections:        make(map[*ravenserver.Conn]*connectionAuthState),
	}
	srv := ravenserver.NewServer(b, ravenserver.ServerConfig{
		Domain:               resolvedCfg.Domain,
		Addr:                 resolvedCfg.Addr,
		TLSConfig:            tlsConfig,
		MaxRecipients:        maxSubmissionRecipients,
		MaxReceivedHeaders:   3,
		EnableCHUNKING:       true,
		ErrorLog:             ravenLogger{logger: logger},
		AllowInsecureAuth:    false,
		EnableSMTPUTF8:       true,
		EnableREQUIRETLS:     true,
		EnableDELIVERBY:      true,
		DeliveryByMinSeconds: deliveryByMinSeconds,
		EnableBINARYMIME:     true,
		HeaderFixups:         submissionHeaderFixups(resolvedCfg.HeaderFixups),
	})

	return &Service{
		logger:             logger,
		server:             srv,
		addr:               resolvedCfg.Addr,
		domain:             resolvedCfg.Domain,
		sourceAbuse:        sourceAbuse,
		reputationThrottle: reputationThrottle,
	}, nil
}

// droppedAcceptanceTasks describes, for each recipient of a dropped message, the accepted event
// its listener is notified of, and stores the copy the events link to. A failure only costs the
// notifications, as it did when the copy was a shared spool file.
func (s *session) droppedAcceptanceTasks(ctx context.Context, scratch *scratchCopy, input egressTaskInput) []*events.SmtpEgressTask {
	tasks := make([]*events.SmtpEgressTask, 0, len(s.to))
	for _, recipient := range s.to {
		input.recipients = []string{recipient}
		task, err := buildDroppedAcceptanceTask(input)
		if err != nil {
			s.logger.WarnContext(ctx, "failed to build dropped-message acceptance notification", "err", err)
			continue
		}
		tasks = append(tasks, task)
	}
	if len(tasks) == 0 {
		return nil
	}
	if err := scratch.accept(ctx, s.egressPublisher.acceptor, input.acceptedAt, nil); err != nil {
		s.logger.WarnContext(ctx, "failed to store dropped message for its acceptance notifications", "err", err)
		return nil
	}
	for _, task := range tasks {
		scratch.storedPayload(task.GetPayload())
	}
	return tasks
}

// publishAcceptanceNotifications publishes the accepted event of each task. Each event describes
// the stored copy with the recipient's own headers, as the message was built for that recipient.
func (s *session) publishAcceptanceNotifications(ctx context.Context, scratch *scratchCopy, tasks []*events.SmtpEgressTask, recipientHeaders map[string]string, acceptedAt time.Time) {
	if s.notifications.Builder == nil || s.notifications.Publisher == nil {
		return
	}
	for _, task := range tasks {
		if task == nil || task.GetMetadata() == nil || task.GetPayload() == nil {
			continue
		}
		metadata := task.GetMetadata()
		headers, err := scratch.headers(recipientHeaders[metadata.GetTaskId()])
		if err != nil {
			s.logger.WarnContext(ctx, "failed to read submission acceptance notification headers", "err", err)
			continue
		}
		notificationTask := &events.AcceptedMessage{Metadata: metadata, Payload: task.GetPayload()}
		body, err := s.notifications.Builder.BuildStoredAcceptancePayload(notificationTask, headers, 1, acceptedAt, false)
		if err != nil {
			s.logger.WarnContext(ctx, "failed to encode submission acceptance notification", "err", err)
			continue
		}
		if err := s.notifications.Publisher.Publish(ctx, metadata.GetTenantId(), metadata.GetListenerId(), mailnotify.KindAccepted, metadata.GetTaskId(), body); err != nil {
			s.logger.WarnContext(ctx, "failed to publish submission acceptance notification", "err", err)
		}
	}
}

// submissionHeaderFixups maps the submission listener's RFC 5322 repair switch
// to raven's header fixups. Repair is enabled by default because some mail
// clients emit non-compliant headers (for example, a Return-Path after regular
// headers and without angle brackets) that raven correctly rejects. All
// available fixes are applied; the switch exists so the listener can be
// returned to strict validation if a client depends on its own signature.
func submissionHeaderFixups(cfg config.SMTPSubmissionHeaderFixups) ravenserver.HeaderFixupOptions {
	if !cfg.Enabled {
		return ravenserver.HeaderFixupOptions{}
	}
	return ravenserver.AllHeaderFixups()
}

// ListenAndServe blocks until the listener exits or ctx is cancelled.
func (s *Service) ListenAndServe(ctx context.Context) error {
	s.logger.Info("starting smtp submission listener", "addr", s.addr, "domain", s.domain)
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.addr, err)
	}
	defer func() { _ = listener.Close() }()
	if err := s.Serve(ctx, listener); err != nil {
		return fmt.Errorf("listen and serve: %w", err)
	}
	return nil
}

// Serve applies connection admission before handing accepted connections to Raven.
func (s *Service) Serve(ctx context.Context, listener net.Listener) error {
	admission := &sourceAdmissionListener{
		Listener: listener,
		ctx:      ctx,
		controls: s.sourceAbuse,
		logger:   s.logger,
	}
	return s.server.Serve(ctx, admission)
}

// ReputationThrottleReadinessCheck verifies the reputation-throttle backend
// for readiness. An unconfigured service reports ready.
func (s *Service) ReputationThrottleReadinessCheck(ctx context.Context) error {
	if s == nil || s.reputationThrottle == nil {
		return nil
	}
	return s.reputationThrottle.Ping(ctx)
}

// SourceAbuseReadinessCheck verifies the configured distributed source-control backend.
func (s *Service) SourceAbuseReadinessCheck(ctx context.Context) error {
	if s == nil || s.sourceAbuse == nil {
		return nil
	}
	return s.sourceAbuse.Ping(ctx)
}

// Close releases the submission service's TLS reloader, throttle, and
// source-abuse backend resources. It is safe on a nil service.
func (s *Service) Close() error {
	if s != nil && s.tlsReloader != nil {
		s.tlsReloader.Close()
	}
	if s != nil && s.reputationThrottle != nil {
		s.reputationThrottle.Close()
	}
	if s != nil && s.sourceAbuse != nil {
		s.sourceAbuse.Close()
	}
	return nil
}

func firstNotificationOptions(options []mailnotify.ProducerOptions) mailnotify.ProducerOptions {
	if len(options) == 0 {
		return mailnotify.ProducerOptions{}
	}
	return options[0]
}

type backend struct {
	logger             *slog.Logger
	tracer             trace.Tracer
	domain             string
	auth               authVerifier
	scratchDir         string
	capacity           *accept.Capacity
	rules              ruleStore
	evaluator          scriptRouter
	metrics            metrics
	egressPublisher    *egressTaskPublisher
	notifications      mailnotify.ProducerOptions
	sourceAbuse        *sourceAbuseControls
	reputationThrottle *reputationThrottle
	abuseControls      abuseControlStore
	tenantState        tenantSuspensionStore
	connectionsMu      sync.Mutex
	connections        map[*ravenserver.Conn]*connectionAuthState
}

type connectionAuthState struct {
	mu      sync.RWMutex
	binding authResult
	bound   bool
}

func (s *connectionAuthState) load() (authResult, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneAuthResult(s.binding), s.bound
}

func (s *connectionAuthState) store(binding authResult) {
	s.mu.Lock()
	s.binding = cloneAuthResult(binding)
	s.bound = validAuthBinding(binding)
	s.mu.Unlock()
}

func (s *connectionAuthState) clear() {
	s.mu.Lock()
	s.binding = authResult{}
	s.bound = false
	s.mu.Unlock()
}

func (b *backend) connectionState(conn *ravenserver.Conn) *connectionAuthState {
	b.connectionsMu.Lock()
	if b.connections == nil {
		b.connections = make(map[*ravenserver.Conn]*connectionAuthState)
	}
	state := b.connections[conn]
	if state == nil {
		state = &connectionAuthState{}
		b.connections[conn] = state
		go func() {
			<-conn.Context().Done()
			b.connectionsMu.Lock()
			delete(b.connections, conn)
			b.connectionsMu.Unlock()
		}()
	}
	b.connectionsMu.Unlock()
	return state
}

// NewSession implements the NewSession control-plane operation for the calling tenant.
func (b *backend) NewSession(conn *ravenserver.Conn) (ravenserver.Session, error) {
	sessionID := uuid.NewString()
	logger := b.logger.With(
		"session_id", sessionID,
	)
	ctx, span := b.tracer.Start(conn.Context(), "smtp.submission.session", trace.WithAttributes(
		attribute.String("corbie.smtp.session_id", sessionID),
		attribute.String("corbie.smtp.remote_addr", remoteAddr(conn)),
		attribute.String("corbie.smtp.local_addr", localAddr(conn)),
		attribute.Bool("corbie.smtp.tls_active", conn.TLS() != nil),
	))
	if err := b.capacity.Admit(); err != nil {
		recordSpanError(span, err)
		span.End()
		return nil, podBusyReply(err)
	}
	connectionState := b.connectionState(conn)
	var binding authResult
	if conn.Authenticated() {
		binding, _ = connectionState.load()
	} else {
		connectionState.clear()
	}
	telemetry.LoggerWithTrace(logger, ctx).Debug("smtp submission session initialized", "tls_active", conn.TLS() != nil, "tls_version", tlsVersion(conn))
	b.metrics.addActiveSession(ctx, 1)

	return &session{
		logger:              logger,
		tracer:              b.tracer,
		ctx:                 ctx,
		span:                span,
		sessionID:           sessionID,
		domain:              b.domain,
		conn:                conn,
		connectionState:     connectionState,
		auth:                b.auth,
		scratchDir:          b.scratchDir,
		capacity:            b.capacity,
		rules:               b.rules,
		evaluator:           b.evaluator,
		metrics:             b.metrics,
		egressPublisher:     b.egressPublisher,
		notifications:       b.notifications,
		sourceAbuse:         b.sourceAbuse,
		reputationThrottle:  b.reputationThrottle,
		abuseControls:       b.abuseControls,
		tenantState:         b.tenantState,
		stateChecksRequired: true,
		bodyType:            ravenserver.Body7Bit,
		requiresUTF8:        false,
		requireTLS:          false,
		tenantID:            binding.tenantID,
		listener:            binding.listener,
	}, nil
}

type session struct {
	logger *slog.Logger
	tracer trace.Tracer
	//nolint:containedctx // Session-scoped context spanning the SMTP connection.
	ctx                 context.Context
	span                trace.Span
	sessionID           string
	domain              string
	conn                *ravenserver.Conn
	connectionState     *connectionAuthState
	auth                authVerifier
	scratchDir          string
	capacity            *accept.Capacity
	rules               ruleStore
	evaluator           scriptRouter
	metrics             metrics
	egressPublisher     *egressTaskPublisher
	notifications       mailnotify.ProducerOptions
	sourceAbuse         *sourceAbuseControls
	reputationThrottle  *reputationThrottle
	abuseControls       abuseControlStore
	tenantState         tenantSuspensionStore
	stateChecksRequired bool
	logoutOnce          sync.Once
	tenantID            uuid.UUID
	listener            db.Listener
	bodyType            ravenserver.BodyType
	requiresUTF8        bool
	requireTLS          bool
	deliveryBy          *ravenserver.DeliveryBy
	from                string
	to                  []string
	acceptedMessages    int
	transactionRef      string
	dataSuccessResponse string
}

var _ ravenserver.DataSuccessResponseProvider = (*session)(nil)

func (s *session) scratchRoot() string {
	return s.scratchDir
}

// AuthMechanisms implements the AuthMechanisms control-plane operation for the calling tenant.
func (s *session) AuthMechanisms() []string {
	return []string{"PLAIN", "LOGIN"}
}

// Auth implements the Auth control-plane operation for the calling tenant.
func (s *session) Auth(mech string) (sasl.Server, error) {
	mechanism := strings.ToUpper(mech)
	switch mechanism {
	case "PLAIN":
		return sasl.NewPlainServer(func(creds *sasl.Credentials) error {
			return s.verifyCredentials(mechanism, creds)
		}), nil
	case "LOGIN":
		return sasl.NewLoginServer(func(creds *sasl.Credentials) error {
			return s.verifyCredentials(mechanism, creds)
		}), nil
	default:
		err := fmt.Errorf("unsupported auth mechanism %q", mechanism)
		s.metrics.recordAuthFailure(s.ctx, mechanism, "unsupported_mechanism")
		telemetry.LoggerWithTrace(s.logger, s.ctx).Warn("smtp auth mechanism rejected", "auth_mechanism", mechanism, "err", err)
		return nil, err
	}
}

// Mail implements the Mail control-plane operation for the calling tenant.
func (s *session) Mail(from string, opts *ravenserver.MailOptions) (resultErr error) {
	ctx, span := s.startSpan("smtp.submission.mail", attribute.String("corbie.smtp.mail_from", from))
	commandStartedAt := time.Now()
	commandReason := ""
	defer func() {
		s.finishCommand(ctx, span, "MAIL", commandStartedAt, resultErr, commandReason)
	}()

	if err := s.checkAuth(ctx, "MAIL"); err != nil {
		commandReason = submissionCommandReason(err)
		return err
	}
	if err := s.checkTenantSuspension(ctx); err != nil {
		commandReason = "tenant_suspended"
		return err
	}
	if err := s.checkOutboundAbusePause(ctx); err != nil {
		commandReason = "abuse_paused"
		return err
	}
	var (
		verifiedDomain db.Domain
		senderErr      error
	)
	if parsedFrom, err := mailaddr.ParseEnvelope(from); err != nil {
		senderErr = fmt.Errorf("parse MAIL FROM address: %w", err)
	} else {
		verifiedDomain, senderErr = s.resolveVerifiedSendingDomain(ctx, parsedFrom.Domain)
	}
	if senderErr != nil {
		commandReason = sendingDomainRejectionReason(senderErr)
		smtpCode := 550
		enhancedCode := ravenserver.EnhancedCode{5, 7, 1}
		message := "MAIL FROM must use a verified domain granted to this submission listener"
		if errors.Is(senderErr, errSendingDomainLookup) {
			smtpCode = 451
			enhancedCode = ravenserver.EnhancedCode{4, 3, 0}
			message = "unable to verify MAIL FROM domain authorization"
		}
		rejectedErr := &ravenserver.SMTPError{
			Code:         smtpCode,
			EnhancedCode: enhancedCode,
			Message:      message,
		}
		recordSpanError(span, senderErr)
		s.span.AddEvent("smtp submission command rejected", trace.WithAttributes(
			attribute.String("corbie.smtp.command", "MAIL"),
			attribute.String("corbie.smtp.rejection_reason", commandReason),
		))
		telemetry.LoggerWithTrace(s.logger, ctx).Warn(
			"rejected smtp submission command",
			telemetry.AppendMailboxFields([]any{
				"command", "MAIL",
				"reason", commandReason,
				"err", senderErr,
			}, "mail_from", from)...,
		)
		return rejectedErr
	}
	span.SetAttributes(attribute.String("corbie.smtp.verified_sending_domain", verifiedDomain.DomainName))

	s.bodyType = ravenserver.Body7Bit
	s.requiresUTF8 = false
	s.requireTLS = false
	s.deliveryBy = nil
	s.from = from
	s.to = nil
	if opts != nil {
		s.bodyType = opts.Body
		s.requiresUTF8 = opts.UTF8
		s.requireTLS = opts.RequireTLS
		s.deliveryBy = opts.DeliveryBy
	}
	telemetry.LoggerWithTrace(s.logger, ctx).Debug(
		"smtp mail from accepted",
		"verified_sending_domain", verifiedDomain.DomainName,
		"mail_from_domain", telemetry.MailboxDomain(from),
		"body_type", s.bodyType,
		"requires_utf8", s.requiresUTF8,
		"require_tls", s.requireTLS,
	)
	return nil
}

// Rcpt implements the Rcpt control-plane operation for the calling tenant.
func (s *session) Rcpt(to string, _ *ravenserver.RcptOptions) (resultErr error) {
	ctx, span := s.startSpan("smtp.submission.rcpt", attribute.String("corbie.smtp.recipient", to))
	commandStartedAt := time.Now()
	commandReason := ""
	defer func() {
		s.finishCommand(ctx, span, "RCPT", commandStartedAt, resultErr, commandReason)
	}()

	if err := s.checkAuth(ctx, "RCPT"); err != nil {
		commandReason = submissionCommandReason(err)
		return err
	}
	s.to = append(s.to, to)
	telemetry.LoggerWithTrace(s.logger, ctx).Debug("smtp recipient accepted", "recipient_count", len(s.to))
	return nil
}

// Data is Raven's completed-message handler for both DATA and the final BDAT chunk.
// Rejections from either SMTP transfer mode therefore share rejectDataMessage.
func (s *session) Data(headers ravenserver.MessageHeaders, body io.Reader) (resultErr error) {
	transactionRef := uuid.NewString()
	s.transactionRef = transactionRef
	s.dataSuccessResponse = ""
	headerBytes := int64(len(headers))
	ctx, span := s.startSpan(
		"smtp.submission.data",
		attribute.String("corbie.smtp.mail_from", s.from),
		attribute.Int("corbie.smtp.recipient_count", len(s.to)),
		attribute.Int64("corbie.smtp.header_bytes", headerBytes),
		attribute.String("corbie.smtp.transaction_ref", transactionRef),
	)
	commandStartedAt := time.Now()
	commandReason := ""
	rejectData := func(rejection dataRejection) error {
		commandReason = rejection.reason
		return s.rejectDataMessage(ctx, span, rejection)
	}
	defer func() {
		s.finishCommand(ctx, span, "DATA", commandStartedAt, resultErr, commandReason)
	}()

	if err := s.checkAuth(ctx, "DATA"); err != nil {
		commandReason = submissionCommandReason(err)
		return err
	}

	parsedHeaders := mail.ParseHeaders(headers)
	if err := validateSubmissionHeaders(parsedHeaders); err != nil {
		commandReason = "invalid_headers"
		return s.rejectInvalidSubmissionHeaders(ctx, span, &parsedHeaders, err, commandReason)
	}
	clientMessageID := strings.TrimSpace(parsedHeaders.Get(messageIDHeader))
	messageRef := submissionMessageRef(s.tenantID, s.listener.ID, clientMessageID, transactionRef)
	verifiedFromDomains, err := s.validateFromHeaderDomains(ctx, parsedHeaders.Get("From"))
	if err != nil {
		reason := sendingDomainRejectionReason(err)
		smtpCode := 550
		enhancedCode := ravenserver.EnhancedCode{5, 7, 1}
		message := "From header must use a verified domain granted to this submission listener"
		logLevel := slog.LevelWarn
		if errors.Is(err, errSendingDomainLookup) {
			smtpCode = 451
			enhancedCode = ravenserver.EnhancedCode{4, 3, 0}
			message = "unable to verify From header domain authorization"
			logLevel = slog.LevelError
		}
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         smtpCode,
				EnhancedCode: enhancedCode,
				Message:      message,
			},
			cause:       err,
			headerBytes: headerBytes,
			reason:      reason,
			logLevel:    logLevel,
			logMessage:  "rejected smtp submission message",
		})
	}
	if len(verifiedFromDomains) > 0 {
		verifiedDomainNames := make([]string, 0, len(verifiedFromDomains))
		for _, verifiedDomain := range verifiedFromDomains {
			verifiedDomainNames = append(verifiedDomainNames, verifiedDomain.DomainName)
		}
		span.SetAttributes(attribute.StringSlice("corbie.smtp.from_verified_domains", verifiedDomainNames))
	}

	stripReservedHeaders(&parsedHeaders)

	updatedRecipients, bccRecipientCount, err := stripBccHeaders(&parsedHeaders, s.to)
	if err != nil {
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to process Bcc header",
			},
			cause:       err,
			headerBytes: headerBytes,
			reason:      "bcc_processing_failed",
			logLevel:    slog.LevelError,
			logMessage:  "failed to process smtp submission bcc header",
		})
	}
	if err := validateSubmissionRecipientCount(updatedRecipients); err != nil {
		return rejectData(tooManySubmissionRecipientsRejection(headerBytes, err))
	}
	s.to = updatedRecipients
	span.SetAttributes(attribute.Int("corbie.smtp.recipient_count", len(s.to)))
	if bccRecipientCount > 0 {
		span.SetAttributes(attribute.Int("corbie.smtp.bcc_recipient_count", bccRecipientCount))
	}

	routingDecision, err := s.resolveRoutingDecision(ctx, parsedHeaders, messageRef, headerBytes)
	if err != nil {
		if errors.Is(err, errSubmissionRecipientLimit) {
			return rejectData(tooManySubmissionRecipientsRejection(headerBytes, err))
		}
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to resolve routing action",
			},
			cause:       err,
			headerBytes: headerBytes,
			reason:      "routing_evaluation_failed",
			logLevel:    slog.LevelError,
			logMessage:  "smtp submission routing evaluation failed",
		})
	}
	if len(routingDecision.AdditionalRecipients) > 0 {
		s.to = actionvalidation.MergeRecipients(s.to, routingDecision.AdditionalRecipients)
		span.SetAttributes(attribute.Int("corbie.smtp.recipient_count", len(s.to)))
	}
	if err := validateSubmissionRecipientCount(s.to); err != nil {
		return rejectData(tooManySubmissionRecipientsRejection(headerBytes, err))
	}
	routingAttrs := routingDecision.traceAttributes()
	span.SetAttributes(routingAttrs...)
	s.span.AddEvent("smtp submission routing resolved", trace.WithAttributes(routingAttrs...))

	terminalAction, err := resolveTerminalAction(routingDecision)
	if err != nil {
		logFields := []any{
			"routing_terminal_action", routingDecision.TerminalAction,
			"routing_used_listener_default", routingDecision.UsedListenerDefault,
		}
		if revision := routingDecision.scriptRevision(); revision > 0 {
			logFields = append(logFields, "routing_script_revision", revision)
		}
		return s.rejectDataMessage(ctx, span, dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to prepare terminal routing action",
			},
			cause:          err,
			headerBytes:    headerBytes,
			reason:         "routing_action_failed",
			logLevel:       slog.LevelError,
			logMessage:     "smtp submission routing action failed",
			extraLogFields: logFields,
		})
	}

	var bodyBytes int64
	messageBytes := headerBytes

	if terminalAction.smtpError != nil {
		rejectedAttrs := []attribute.KeyValue{
			attribute.String("corbie.smtp.rejection_reason", "routing_reject"),
			attribute.Int64("corbie.smtp.header_bytes", headerBytes),
			attribute.Int64("corbie.smtp.body_bytes", bodyBytes),
			attribute.Int64("corbie.smtp.message_bytes", messageBytes),
			attribute.Int("corbie.smtp.recipient_count", len(s.to)),
			attribute.String("corbie.smtp.disposition", terminalAction.disposition),
		}
		rejectedAttrs = append(rejectedAttrs, routingAttrs...)
		if terminalAction.auditReason != "" {
			rejectedAttrs = append(rejectedAttrs, attribute.String("corbie.smtp.routing_audit_reason", terminalAction.auditReason))
		}
		commandReason = "routing_reject"
		messageOutcome := "rejected"
		if terminalAction.disposition == "deferred" {
			commandReason = "routing_defer"
			messageOutcome = "deferred"
		}
		span.SetAttributes(
			attribute.String("corbie.smtp.message_outcome", messageOutcome),
			attribute.String("corbie.smtp.disposition", terminalAction.disposition),
			attribute.String("corbie.smtp.rejection_reason", commandReason),
		)
		s.metrics.recordMessageOutcome(ctx, s.listener.StreamType, messageOutcome, routingDecision.TerminalAction, routingDecision.UsedListenerDefault, commandReason)
		recordSpanError(span, terminalAction.smtpError)
		s.span.AddEvent("smtp submission message rejected", trace.WithAttributes(rejectedAttrs...))

		logFields := telemetry.AppendHashedField([]any{
			"recipient_count", len(s.to),
			"header_bytes", headerBytes,
			"body_bytes", bodyBytes,
			"message_bytes", messageBytes,
			"tls_version", tlsVersion(s.conn),
			"accepted_messages", s.acceptedMessages,
			"disposition", terminalAction.disposition,
			"routing_terminal_action", routingDecision.TerminalAction,
			"routing_used_listener_default", routingDecision.UsedListenerDefault,
			"smtp_status_code", terminalAction.smtpError.Code,
			"enhanced_status_code", terminalAction.smtpError.EnhancedCode.String(),
			"message", terminalAction.smtpError.Message,
		}, "auth_identity_hash", s.conn.AuthIdentity())
		logFields = telemetry.AppendMailboxFields(logFields, "mail_from", s.from)
		if revision := routingDecision.scriptRevision(); revision > 0 {
			logFields = append(logFields, "routing_script_revision", revision)
		}
		if terminalAction.auditReason != "" {
			logFields = append(logFields, "routing_audit_reason", terminalAction.auditReason)
		}

		telemetry.LoggerWithTrace(s.logger, ctx).Warn("rejected smtp submission message", logFields...)
		return terminalAction.smtpError
	}

	if terminalAction.smtpDelivery != nil && s.reputationThrottle != nil {
		reservation, limitErr := s.reputationThrottle.Reserve(ctx, s.tenantID, len(s.to))
		if limitErr != nil {
			return rejectData(dataRejection{
				smtpError:   smtpReputationRateLimitError(limitErr),
				cause:       limitErr,
				headerBytes: headerBytes,
				reason:      "rate_limited",
				logLevel:    slog.LevelWarn,
				logMessage:  "rejected smtp submission message",
			})
		}
		defer func() {
			if releaseErr := reservation.Release(ctx); releaseErr != nil {
				telemetry.LoggerWithTrace(s.logger, ctx).Warn("failed to release smtp submission reputation throttle reservation", "err", releaseErr)
			}
		}()
	}

	if err := applyHeaderOperations(&parsedHeaders, routingDecision.HeaderOperations); err != nil {
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to apply message header modifications",
			},
			cause:       err,
			headerBytes: headerBytes,
			reason:      "modify_header_failed",
			logLevel:    slog.LevelError,
			logMessage:  "failed to apply smtp submission header modifications",
			extraLogFields: []any{
				"routing_terminal_action", routingDecision.TerminalAction,
				"routing_used_listener_default", routingDecision.UsedListenerDefault,
			},
		})
	}
	if err := validateSubmissionHeaders(parsedHeaders); err != nil {
		commandReason = "invalid_headers_after_modification"
		return s.rejectInvalidSubmissionHeaders(ctx, span, &parsedHeaders, err, commandReason)
	}

	headerPlan, err := prepareHeaders(&parsedHeaders, s.domain, len(s.to))
	if err != nil {
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to generate message identifier",
			},
			cause:       err,
			headerBytes: headerBytes,
			reason:      "message_id_generation_failed",
			logLevel:    slog.LevelError,
			logMessage:  "failed to stamp smtp submission message identifiers",
		})
	}
	if err := validateSubmissionHeaders(parsedHeaders); err != nil {
		commandReason = "invalid_headers_after_message_id"
		return s.rejectInvalidSubmissionHeaders(ctx, span, &parsedHeaders, err, commandReason)
	}
	span.SetAttributes(attribute.String("corbie.smtp.x_mxr_id", headerPlan.submissionMessageID))
	if headerPlan.finalMessageID != "" {
		span.SetAttributes(attribute.String("corbie.smtp.message_id", headerPlan.finalMessageID))
	}
	if headerPlan.originalMessageID != "" {
		span.SetAttributes(attribute.String("corbie.smtp.original_message_id", headerPlan.originalMessageID))
	}
	acceptedAt := time.Now().UTC()

	if body == nil {
		body = strings.NewReader("")
	}
	bodyRelPath := bodyScratchRelativePath(s.tenantID, s.listener.ID, headerPlan.submissionMessageID, acceptedAt)
	bodyPath, bodyBytes, bodyHas8Bit, err := streamBodyToSpool(s.scratchRoot(), bodyRelPath, body)
	if err != nil {
		if errors.Is(err, ravenio.Err8BitIn7BitMode) {
			// The body carries 8-bit bytes but the envelope declared 7BIT
			// (RFC 6152). Resending identical content cannot succeed, so this is
			// a permanent failure rather than a transient spool fault.
			return rejectData(dataRejection{
				smtpError: &ravenserver.SMTPError{
					Code:         554,
					EnhancedCode: ravenserver.EnhancedCode{5, 6, 0},
					Message:      "message body is not 7-bit clean; resend with BODY=8BITMIME",
				},
				cause:       err,
				headerBytes: headerBytes,
				reason:      "body_not_7bit_clean",
				logLevel:    slog.LevelWarn,
				logMessage:  "rejected smtp submission message body containing 8-bit data in 7BIT mode",
			})
		}
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to spool message body",
			},
			cause:       err,
			headerBytes: headerBytes,
			reason:      "body_spool_failed",
			logLevel:    slog.LevelError,
			logMessage:  "failed to spool smtp submission message body",
		})
	}
	// A client may declare BODY=8BITMIME for a 7-bit body; only require the
	// extension downstream when the accepted body actually contains 8-bit bytes.
	s.bodyType = mailbody.EffectiveBodyType(s.bodyType, bodyHas8Bit)
	defer os.Remove(bodyPath) //nolint:errcheck
	s.capacity.UseScratch(bodyBytes)
	defer s.capacity.FreeScratch(bodyBytes)

	messageBytes = headerBytes + bodyBytes
	span.SetAttributes(attribute.Int64("corbie.smtp.message_bytes", messageBytes))

	bodyFile, openErr := scratchfs.Open(s.scratchRoot(), bodyPath)
	if openErr != nil {
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to open spooled message body",
			},
			cause:        openErr,
			headerBytes:  headerBytes,
			bodyBytes:    bodyBytes,
			hasBodyBytes: true,
			reason:       "body_open_failed",
			logLevel:     slog.LevelError,
			logMessage:   "failed to open spooled smtp submission message body",
		})
	}
	mimeErr := mail.ValidateMIMEStream(parsedHeaders, bodyFile, mail.MIMEWalkOptions{})
	if closeErr := bodyFile.Close(); closeErr != nil && mimeErr == nil {
		mimeErr = fmt.Errorf("close spooled message body %q: %w", bodyPath, closeErr)
	}
	if mimeErr != nil {
		err = mimeErr
	}
	if err != nil {
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         550,
				EnhancedCode: ravenserver.EnhancedCode{5, 6, 0},
				Message:      fmt.Sprintf("invalid message body: %v", err),
			},
			cause:        err,
			headerBytes:  headerBytes,
			bodyBytes:    bodyBytes,
			hasBodyBytes: true,
			reason:       "invalid_body",
			logLevel:     slog.LevelWarn,
			logMessage:   "rejected smtp submission message",
		})
	}

	scratch, err := prepareScratchCopy(s.scratchRoot(), s.tenantID, s.listener.ID, headerPlan, bodyPath, acceptedAt)
	if err != nil {
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to prepare message",
			},
			cause:        err,
			headerBytes:  headerBytes,
			bodyBytes:    bodyBytes,
			hasBodyBytes: true,
			reason:       "message_copy_failed",
			logLevel:     slog.LevelError,
			logMessage:   "failed to copy smtp submission message to scratch",
		})
	}
	defer scratch.remove()
	s.capacity.UseScratch(scratch.size)
	defer s.capacity.FreeScratch(scratch.size)
	var canonicalMessageBytes int64
	var notificationTasks []*events.SmtpEgressTask
	var egressTasks int
	recipientHeaders := map[string]string{}
	if terminalAction.disposition != "dropped" {
		if terminalAction.smtpDelivery != nil {
			tasks, buildErr := buildEgressTasks(egressTaskInput{
				tenantID:        s.tenantID,
				listenerID:      s.listener.ID,
				domain:          s.domain,
				acceptedAt:      acceptedAt,
				copy:            scratch,
				mailFrom:        s.from,
				recipients:      s.to,
				bodyType:        s.bodyType,
				requireTLS:      s.requireTLS,
				deliveryBy:      s.deliveryBy,
				headerPlan:      headerPlan,
				transactionRef:  messageRef,
				bodyPath:        bodyPath,
				streamType:      s.listener.StreamType,
				routingDecision: routingDecision,
				deduplicate:     clientMessageID != "",
			}, terminalAction.smtpDelivery)
			if buildErr != nil {
				if _, ok := errors.AsType[invalidSubmissionHeadersError](buildErr); ok {
					commandReason = "invalid_headers_after_message_id"
					return s.rejectInvalidSubmissionHeaders(ctx, span, &parsedHeaders, buildErr, commandReason)
				}
				return rejectData(dataRejection{
					smtpError: &ravenserver.SMTPError{
						Code:         451,
						EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
						Message:      "unable to prepare egress tasks",
					},
					cause:        buildErr,
					headerBytes:  headerBytes,
					bodyBytes:    bodyBytes,
					hasBodyBytes: true,
					reason:       "egress_task_build_failed",
					logLevel:     slog.LevelError,
					logMessage:   "failed to build smtp submission egress tasks",
					extraLogFields: []any{
						"routing_terminal_action", routingDecision.TerminalAction,
						"routing_used_listener_default", routingDecision.UsedListenerDefault,
					},
				})
			}
			egressTasks = len(tasks)
			notificationTasks = tasks
			for _, task := range tasks {
				recipientHeaders[task.GetMetadata().GetTaskId()] = string(task.GetHeaderBlock())
			}
			span.SetAttributes(attribute.Int("corbie.smtp.egress_task_count", egressTasks))

			acceptTasks, err := s.egressPublisher.acceptTasks(
				ctx,
				tasks,
				terminalAction.smtpDelivery,
				s.listener.StreamType,
				submissionDedupeSource(clientMessageID, transactionRef),
			)
			if err == nil {
				err = scratch.accept(ctx, s.egressPublisher.acceptor, acceptedAt, acceptTasks)
			}
			if err != nil {
				return rejectData(dataRejection{
					smtpError: &ravenserver.SMTPError{
						Code:         451,
						EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
						Message:      "unable to publish egress tasks",
					},
					cause:        err,
					headerBytes:  headerBytes,
					bodyBytes:    bodyBytes,
					hasBodyBytes: true,
					reason:       "egress_task_publish_failed",
					logLevel:     slog.LevelError,
					logMessage:   "failed to publish smtp submission egress tasks",
					extraLogFields: []any{
						"routing_terminal_action", routingDecision.TerminalAction,
						"routing_used_listener_default", routingDecision.UsedListenerDefault,
					},
				})
			}
			canonicalMessageBytes = scratch.object.Size
			span.SetAttributes(
				attribute.String("corbie.smtp.payload_storage", "spool"),
				attribute.Int64("corbie.smtp.canonical_message_bytes", canonicalMessageBytes),
				attribute.String("corbie.smtp.spool_key", scratch.object.Key),
			)
		}
	}
	if err := mailledger.PublishAcceptanceBatchRequired(ctx, s.egressPublisher.pub, messageRef, []mailledger.AcceptanceInput{{
		EventType:      events.MailEventType_MAIL_EVENT_TYPE_MESSAGE_SUBMISSION_ACCEPTED,
		SourceService:  mailledger.SourceSMTPSubmission,
		TenantID:       s.tenantID.String(),
		ListenerID:     s.listener.ID.String(),
		Direction:      events.MailDirection_MAIL_DIRECTION_OUTBOUND,
		StreamType:     toEgressMailStreamType(s.listener.StreamType),
		TransactionRef: messageRef,
		Sender:         s.from,
		SizeBytes:      uint64(messageBytes), // #nosec G115 -- byte count just written is non-negative
		OccurredAt:     acceptedAt,
	}}); err != nil {
		return rejectData(dataRejection{
			smtpError: &ravenserver.SMTPError{
				Code:         451,
				EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
				Message:      "unable to record accepted message",
			},
			cause:        err,
			headerBytes:  headerBytes,
			bodyBytes:    bodyBytes,
			hasBodyBytes: true,
			reason:       "acceptance_publish_failed",
			logLevel:     slog.LevelError,
			logMessage:   "failed to publish smtp submission acceptance fact",
		})
	}
	if len(notificationTasks) == 0 && terminalAction.disposition == "dropped" && s.notifications.Builder != nil && s.notifications.Publisher != nil {
		notificationTasks = s.droppedAcceptanceTasks(ctx, scratch, egressTaskInput{
			tenantID: s.tenantID, listenerID: s.listener.ID, domain: s.domain,
			acceptedAt: acceptedAt, copy: scratch, mailFrom: s.from,
			bodyType: s.bodyType, requireTLS: s.requireTLS,
			deliveryBy: s.deliveryBy, headerPlan: headerPlan, transactionRef: messageRef,
			bodyPath: bodyPath, streamType: s.listener.StreamType, routingDecision: routingDecision,
		})
	}
	s.publishAcceptanceNotifications(ctx, scratch, notificationTasks, recipientHeaders, acceptedAt)
	s.dataSuccessResponse = "message_ref=" + messageRef

	span.SetAttributes(
		attribute.String("corbie.smtp.message_outcome", "accepted"),
		attribute.String("corbie.smtp.disposition", terminalAction.disposition),
		attribute.String("corbie.smtp.message_ref", messageRef),
	)
	s.metrics.recordMessageOutcome(ctx, s.listener.StreamType, terminalAction.disposition, routingDecision.TerminalAction, routingDecision.UsedListenerDefault, "")
	s.metrics.recordAcceptedMessage(
		ctx,
		s.listener.StreamType,
		terminalAction.disposition,
		routingDecision.TerminalAction,
		routingDecision.UsedListenerDefault,
		len(s.to),
		egressTasks,
		messageBytes,
	)
	s.acceptedMessages++
	acceptedAttrs := []attribute.KeyValue{
		attribute.Int64("corbie.smtp.header_bytes", headerBytes),
		attribute.Int64("corbie.smtp.body_bytes", bodyBytes),
		attribute.Int64("corbie.smtp.message_bytes", messageBytes),
		attribute.Int("corbie.smtp.recipient_count", len(s.to)),
		attribute.String("corbie.smtp.disposition", terminalAction.disposition),
	}
	acceptedAttrs = append(acceptedAttrs, routingAttrs...)
	if egressTasks > 0 {
		acceptedAttrs = append(acceptedAttrs, attribute.Int("corbie.smtp.egress_task_count", egressTasks))
	}
	if terminalAction.auditReason != "" {
		acceptedAttrs = append(acceptedAttrs, attribute.String("corbie.smtp.routing_audit_reason", terminalAction.auditReason))
	}
	if scratch.object.Key != "" {
		acceptedAttrs = append(
			acceptedAttrs,
			attribute.String("corbie.smtp.payload_storage", "spool"),
			attribute.Int64("corbie.smtp.canonical_message_bytes", canonicalMessageBytes),
			attribute.String("corbie.smtp.spool_key", scratch.object.Key),
		)
	}
	s.span.AddEvent("smtp submission message accepted", trace.WithAttributes(acceptedAttrs...))

	logFields := telemetry.AppendHashedField([]any{
		"message_ref", messageRef,
		"recipient_count", len(s.to),
		"header_bytes", headerBytes,
		"body_bytes", bodyBytes,
		"message_bytes", messageBytes,
		"tls_version", tlsVersion(s.conn),
		"accepted_messages", s.acceptedMessages,
		"disposition", terminalAction.disposition,
	}, "auth_identity_hash", s.conn.AuthIdentity())
	logFields = telemetry.AppendMailboxFields(logFields, "mail_from", s.from)
	if egressTasks > 0 {
		logFields = append(logFields, "egress_task_count", egressTasks)
	}
	if scratch.object.Key != "" {
		logFields = append(logFields, "payload_storage", "spool", "canonical_message_bytes", canonicalMessageBytes)
	}
	logFields = append(
		logFields,
		"routing_terminal_action", routingDecision.TerminalAction,
		"routing_used_listener_default", routingDecision.UsedListenerDefault,
	)
	if revision := routingDecision.scriptRevision(); revision > 0 {
		logFields = append(logFields, "routing_script_revision", revision)
	}
	if terminalAction.auditReason != "" {
		logFields = append(logFields, "routing_audit_reason", terminalAction.auditReason)
	}

	telemetry.LoggerWithTrace(s.logger, ctx).Debug("accepted smtp submission message", logFields...)

	return nil
}

func tooManySubmissionRecipientsRejection(headerBytes int64, cause error) dataRejection {
	return dataRejection{
		smtpError: &ravenserver.SMTPError{
			Code:         552,
			EnhancedCode: ravenserver.EnhancedCode{5, 5, 3},
			Message:      "too many recipients",
		},
		cause:       cause,
		headerBytes: headerBytes,
		reason:      "too_many_recipients",
		logLevel:    slog.LevelWarn,
		logMessage:  "rejected smtp submission message",
	}
}

// DataSuccessResponse implements the DataSuccessResponse control-plane operation for the calling tenant.
func (s *session) DataSuccessResponse() string {
	return s.dataSuccessResponse
}

func (s *session) rejectInvalidSubmissionHeaders(ctx context.Context, span trace.Span, headers *mail.Headers, err error, reason string) error {
	var headerBytes int64
	if headers != nil {
		headerBytes = int64(len(headers.ToRaw()))
	}
	cause := invalidSubmissionHeaderCause(err)
	smtpCode := 550
	enhancedCode := ravenserver.EnhancedCode{5, 6, 0}
	message := fmt.Sprintf("invalid message headers: %v", cause)
	logLevel := slog.LevelWarn
	if submissionFailureNeedsSupportReference(reason) {
		smtpCode = 451
		enhancedCode = ravenserver.EnhancedCode{4, 3, 0}
		message = "unable to prepare message headers"
		logLevel = slog.LevelError
	}

	return s.rejectDataMessage(ctx, span, dataRejection{
		smtpError: &ravenserver.SMTPError{
			Code:         smtpCode,
			EnhancedCode: enhancedCode,
			Message:      message,
		},
		cause:       cause,
		headerBytes: headerBytes,
		reason:      reason,
		logLevel:    logLevel,
		logMessage:  "rejected smtp submission message",
	})
}

// Reset implements the Reset control-plane operation for the calling tenant.
func (s *session) Reset() {
	s.from = ""
	s.to = nil
	s.bodyType = ravenserver.Body7Bit
	s.requiresUTF8 = false
	s.requireTLS = false
	s.deliveryBy = nil
	s.transactionRef = ""
	s.dataSuccessResponse = ""
}

// Logout implements the Logout control-plane operation for the calling tenant.
func (s *session) Logout() error {
	if s.span != nil {
		s.span.SetAttributes(
			attribute.Bool("corbie.smtp.authenticated", s.conn.Authenticated()),
			attribute.Int("corbie.smtp.accepted_messages", s.acceptedMessages),
		)
		if s.tenantID != uuid.Nil {
			s.span.SetAttributes(attribute.String("corbie.smtp.tenant_id", s.tenantID.String()))
		}
		if s.listener.ID != uuid.Nil {
			s.span.SetAttributes(
				attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
				attribute.String("corbie.smtp.listener_type", s.listener.ListenerType),
				attribute.String("corbie.smtp.listener_stream_type", s.listener.StreamType),
			)
		}
		if authIdentity := s.conn.AuthIdentity(); authIdentity != "" {
			s.span.SetAttributes(attribute.String("corbie.smtp.auth_identity", authIdentity))
		}
	}

	logFields := []any{
		"authenticated", s.conn.Authenticated(),
		"accepted_messages", s.acceptedMessages,
	}
	logFields = telemetry.AppendHashedField(logFields, "auth_identity_hash", s.conn.AuthIdentity())
	telemetry.LoggerWithTrace(s.logger, s.ctx).Debug("smtp submission session closed", logFields...)
	s.logoutOnce.Do(func() {
		s.metrics.addActiveSession(s.ctx, -1)
		s.capacity.Leave()
	})

	if s.span != nil {
		s.span.End()
	}
	return nil
}

func (s *session) checkAuth(ctx context.Context, command string) error {
	if s.conn.TLS() == nil {
		err := ravenserver.ErrTLSRequired
		recordSpanError(trace.SpanFromContext(ctx), err)
		s.span.AddEvent("smtp submission command rejected", trace.WithAttributes(
			attribute.String("corbie.smtp.command", command),
			attribute.String("corbie.smtp.rejection_reason", "tls_required"),
		))
		telemetry.LoggerWithTrace(s.logger, ctx).Warn("rejected smtp submission command", "command", command, "reason", "tls_required")
		return err
	}
	if !s.conn.Authenticated() || !s.hasVerifiedBinding() {
		err := ravenserver.ErrAuthRequired
		recordSpanError(trace.SpanFromContext(ctx), err)
		s.span.AddEvent("smtp submission command rejected", trace.WithAttributes(
			attribute.String("corbie.smtp.command", command),
			attribute.String("corbie.smtp.rejection_reason", "auth_required"),
		))
		telemetry.LoggerWithTrace(s.logger, ctx).Warn("rejected smtp submission command", "command", command, "reason", "auth_required")
		return err
	}
	return nil
}

func (s *session) hasVerifiedBinding() bool {
	binding := authResult{tenantID: s.tenantID, listener: s.listener}
	if s.connectionState == nil {
		return validAuthBinding(binding)
	}
	connectionBinding, ok := s.connectionState.load()
	return ok && validAuthBinding(connectionBinding) &&
		connectionBinding.tenantID == binding.tenantID &&
		connectionBinding.listener.ID == binding.listener.ID
}

func validAuthBinding(binding authResult) bool {
	return binding.tenantID != uuid.Nil &&
		binding.listener.ID != uuid.Nil &&
		binding.listener.TenantID == binding.tenantID &&
		binding.listener.ListenerType == listenerType
}

func (s *session) checkOutboundAbusePause(ctx context.Context) error {
	if s.abuseControls == nil || s.tenantID == uuid.Nil {
		if !s.stateChecksRequired {
			return nil
		}
		err := &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to verify outbound sending state",
		}
		recordSpanError(trace.SpanFromContext(ctx), err)
		return err
	}
	paused, err := s.abuseControls.IsTenantOutboundAbusePaused(ctx, s.tenantID)
	if err != nil {
		telemetry.LoggerWithTrace(s.logger, ctx).Warn("failed to check tenant outbound abuse pause", "tenant_id", s.tenantID, "err", err)
		err = &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to verify outbound sending state",
		}
		recordSpanError(trace.SpanFromContext(ctx), err)
		s.span.AddEvent("smtp submission command rejected", trace.WithAttributes(
			attribute.String("corbie.smtp.command", "MAIL"),
			attribute.String("corbie.smtp.rejection_reason", "abuse_pause_check_failed"),
		))
		return err
	}
	if !paused {
		return nil
	}
	// An outbound hold is retryable, so a short hold does not make the client bounce its queue
	// (core/docs/design/delivery.md, "Changed from mxRaven").
	err = &ravenserver.SMTPError{
		Code:         451,
		EnhancedCode: ravenserver.EnhancedCode{4, 7, 1},
		Message:      "outbound sending paused",
	}
	recordSpanError(trace.SpanFromContext(ctx), err)
	s.span.AddEvent("smtp submission command rejected", trace.WithAttributes(
		attribute.String("corbie.smtp.command", "MAIL"),
		attribute.String("corbie.smtp.rejection_reason", "outbound_hold"),
	))
	telemetry.LoggerWithTrace(s.logger, ctx).Warn("rejected smtp submission command", "command", "MAIL", "reason", "outbound_hold")
	return err
}

func (s *session) checkTenantSuspension(ctx context.Context) error {
	if s.tenantState == nil || s.tenantID == uuid.Nil {
		return nil
	}
	suspended, err := s.tenantState.IsTenantSuspended(ctx, s.tenantID)
	if err != nil {
		telemetry.LoggerWithTrace(s.logger, ctx).Warn("failed to check tenant suspension", "tenant_id", s.tenantID, "err", err)
		err = &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to verify tenant state",
		}
		recordSpanError(trace.SpanFromContext(ctx), err)
		s.span.AddEvent("smtp submission command rejected", trace.WithAttributes(
			attribute.String("corbie.smtp.command", "MAIL"),
			attribute.String("corbie.smtp.rejection_reason", "tenant_state_check_failed"),
		))
		return err
	}
	if !suspended {
		return nil
	}
	err = &ravenserver.SMTPError{
		Code:         550,
		EnhancedCode: ravenserver.EnhancedCode{5, 7, 1},
		Message:      "tenant suspended",
	}
	recordSpanError(trace.SpanFromContext(ctx), err)
	s.span.AddEvent("smtp submission command rejected", trace.WithAttributes(
		attribute.String("corbie.smtp.command", "MAIL"),
		attribute.String("corbie.smtp.rejection_reason", "access_hold"),
	))
	telemetry.LoggerWithTrace(s.logger, ctx).Warn("rejected smtp submission command", "command", "MAIL", "reason", "access_hold")
	return err
}

type authVerifier interface {
	Verify(ctx context.Context, creds *sasl.Credentials) (authResult, error)
}

type authStore interface {
	ListListenerCredentialsByUsername(ctx context.Context, username string) ([]db.ListenerCredential, error)
	GetListener(ctx context.Context, id uuid.UUID) (db.Listener, error)
}

type authResult struct {
	tenantID uuid.UUID
	listener db.Listener
}

type databaseAuthVerifier struct {
	queries authStore
	cache   *expirable.LRU[authCacheKey, authResult]
}

type authCacheKey struct {
	authID         string
	passwordDigest [32]byte
}

func newAuthVerifier(queries authStore) authVerifier {
	return databaseAuthVerifier{
		queries: queries,
		cache:   expirable.NewLRU[authCacheKey, authResult](submissionAuthResultCacheSize, nil, submissionAuthResultTTL),
	}
}

// Verify implements the Verify control-plane operation for the calling tenant.
func (a databaseAuthVerifier) Verify(ctx context.Context, creds *sasl.Credentials) (authResult, error) {
	var result authResult

	if creds == nil {
		return result, errInvalidCredentials
	}
	if creds.AuthenticationID == "" || creds.Password == "" {
		return result, errInvalidCredentials
	}
	if creds.Identity() != creds.AuthenticationID {
		return result, errInvalidCredentials
	}

	cacheKey := authCacheKey{
		authID:         creds.AuthenticationID,
		passwordDigest: sha256.Sum256([]byte(creds.Password)),
	}
	if a.cache != nil {
		if cached, ok := a.cache.Get(cacheKey); ok {
			return cloneAuthResult(cached), nil
		}
	}

	candidates, err := a.queries.ListListenerCredentialsByUsername(ctx, creds.AuthenticationID)
	if err != nil {
		return result, fmt.Errorf("listing listener credentials for prefix %q: %w", creds.AuthenticationID, err)
	}

	matches := make([]db.ListenerCredential, 0, 1)
	var verifyErr error
	for _, candidate := range candidates {
		ok, err := credentials.Verify(creds.Password, candidate.SecretHash)
		if err != nil {
			verifyErr = fmt.Errorf("verifying listener credential hash for listener %s: %w", candidate.ListenerID, err)
			continue
		}
		if ok {
			matches = append(matches, candidate)
		}
	}

	switch len(matches) {
	case 0:
		if verifyErr != nil && len(candidates) > 0 {
			return result, verifyErr
		}
		return result, errInvalidCredentials
	case 1:
		matched := matches[0]
		listener, err := a.queries.GetListener(ctx, matched.ListenerID)
		if err != nil {
			return result, fmt.Errorf("loading listener %s: %w", matched.ListenerID, err)
		}
		if listener.ListenerType != listenerType {
			return result, fmt.Errorf("listener %s has type %q", listener.ID, listener.ListenerType)
		}
		if listener.TenantID != matched.TenantID {
			return result, fmt.Errorf("listener %s tenant %s does not match listener credential tenant %s", listener.ID, listener.TenantID, matched.TenantID)
		}

		result.tenantID = matched.TenantID
		result.listener = listener
		if a.cache != nil {
			a.cache.Add(cacheKey, cloneAuthResult(result))
		}
		return result, nil
	default:
		return result, errAmbiguousCredentials
	}
}

func cloneAuthResult(result authResult) authResult {
	result.listener = dbclone.Listener(result.listener)
	return result
}

func (s *session) verifyCredentials(mechanism string, creds *sasl.Credentials) (resultErr error) {
	ctx, span := s.startSpan("smtp.submission.auth", attribute.String("corbie.smtp.auth_mechanism", mechanism))
	commandStartedAt := time.Now()
	commandReason := ""
	defer func() {
		s.finishCommand(ctx, span, "AUTH", commandStartedAt, resultErr, commandReason)
	}()

	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	var authcid string
	if creds != nil {
		authcid = creds.AuthenticationID
	}
	if authcid != "" {
		span.SetAttributes(attribute.String("corbie.smtp.authcid", authcid))
	}
	reject := func(reason string, cause, response error) error {
		commandReason = reason
		s.metrics.recordAuthFailure(ctx, mechanism, reason)
		recordSpanError(span, cause)
		s.span.AddEvent("smtp auth failed", trace.WithAttributes(
			attribute.String("corbie.smtp.auth_mechanism", mechanism),
			attribute.String("corbie.smtp.authcid", authcid),
		))
		logFields := telemetry.AppendHashedField([]any{
			"auth_mechanism", mechanism,
			"reason", reason,
			"err", cause,
		}, "authcid_hash", authcid)
		logger.Warn("smtp auth failed", logFields...)
		return response
	}

	sourceIP := telemetry.HostFromAddr(remoteAddr(s.conn))
	if s.sourceAbuse != nil {
		locked, lockErr := s.sourceAbuse.AuthLocked(ctx, sourceIP)
		if lockErr != nil {
			return reject("source_abuse_backend_error", lockErr, smtpSourceAuthError())
		}
		if locked {
			return reject("source_locked", errors.New("source temporarily locked after authentication failures"), smtpSourceAuthError())
		}
	}

	resolvedAuth, err := s.auth.Verify(ctx, creds)
	if err != nil {
		reason := authFailureReason(err)
		if errors.Is(err, errInvalidCredentials) || errors.Is(err, errAmbiguousCredentials) {
			if s.sourceAbuse != nil {
				locked, limitErr := s.sourceAbuse.RecordAuthFailure(ctx, sourceIP)
				if limitErr != nil {
					return reject("source_abuse_backend_error", limitErr, smtpSourceAuthError())
				}
				if locked {
					return reject("source_locked", err, smtpSourceAuthError())
				}
			}
			return reject(reason, err, err)
		}
		return reject(reason, err, smtpSourceAuthError())
	}

	s.tenantID = resolvedAuth.tenantID
	s.listener = resolvedAuth.listener
	if !validAuthBinding(resolvedAuth) {
		return reject("invalid_listener_binding", errors.New("authentication resolved an invalid tenant/listener binding"), smtpSourceAuthError())
	}
	if s.connectionState == nil {
		return reject("missing_connection_state", errors.New("smtp connection authentication state is unavailable"), smtpSourceAuthError())
	}
	s.connectionState.store(resolvedAuth)
	if s.tenantID != uuid.Nil {
		s.logger = s.logger.With("tenant_id", s.tenantID.String())
	}
	if s.listener.ID != uuid.Nil {
		s.logger = s.logger.With(
			"listener_id", s.listener.ID.String(),
			"listener_type", s.listener.ListenerType,
			"listener_stream_type", s.listener.StreamType,
		)
	}
	logger = telemetry.LoggerWithTrace(s.logger, ctx)

	authIdentity := creds.Identity()
	if authIdentity != "" {
		span.SetAttributes(attribute.String("corbie.smtp.auth_identity", authIdentity))
	}
	span.SetAttributes(
		attribute.String("corbie.smtp.tenant_id", s.tenantID.String()),
		attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
		attribute.String("corbie.smtp.listener_type", s.listener.ListenerType),
		attribute.String("corbie.smtp.listener_stream_type", s.listener.StreamType),
	)
	s.span.SetAttributes(attribute.Bool("corbie.smtp.authenticated", true))
	s.span.SetAttributes(
		attribute.String("corbie.smtp.tenant_id", s.tenantID.String()),
		attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
		attribute.String("corbie.smtp.listener_type", s.listener.ListenerType),
		attribute.String("corbie.smtp.listener_stream_type", s.listener.StreamType),
	)
	if authIdentity != "" {
		s.span.SetAttributes(attribute.String("corbie.smtp.auth_identity", authIdentity))
	}
	s.span.AddEvent("smtp auth succeeded", trace.WithAttributes(
		attribute.String("corbie.smtp.auth_mechanism", mechanism),
		attribute.String("corbie.smtp.auth_identity", authIdentity),
		attribute.String("corbie.smtp.tenant_id", s.tenantID.String()),
		attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
	))
	logFields := telemetry.AppendHashedField([]any{
		"auth_mechanism", mechanism,
	}, "auth_identity_hash", authIdentity)
	logger.Debug("smtp auth succeeded", logFields...)
	return nil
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
	authenticated := s.conn != nil && s.conn.Authenticated()

	baseAttrs := []attribute.KeyValue{
		attribute.String("corbie.smtp.session_id", s.sessionID),
		attribute.String("corbie.smtp.remote_addr", remoteAddr(s.conn)),
		attribute.String("corbie.smtp.local_addr", localAddr(s.conn)),
		attribute.Bool("corbie.smtp.tls_active", s.conn != nil && s.conn.TLS() != nil),
		attribute.Bool("corbie.smtp.authenticated", authenticated),
	}
	if s.tenantID != uuid.Nil {
		baseAttrs = append(baseAttrs, attribute.String("corbie.smtp.tenant_id", s.tenantID.String()))
	}
	if s.listener.ID != uuid.Nil {
		baseAttrs = append(baseAttrs,
			attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
			attribute.String("corbie.smtp.listener_type", s.listener.ListenerType),
			attribute.String("corbie.smtp.listener_stream_type", s.listener.StreamType),
		)
	}
	if s.conn != nil {
		if authIdentity := s.conn.AuthIdentity(); authIdentity != "" {
			baseAttrs = append(baseAttrs, attribute.String("corbie.smtp.auth_identity", authIdentity))
		}
	}
	if tlsVersion := tlsVersion(s.conn); tlsVersion != "" {
		baseAttrs = append(baseAttrs, attribute.String("corbie.smtp.tls_version", tlsVersion))
	}

	return tracer.Start(ctx, name, trace.WithAttributes(append(baseAttrs, attrs...)...))
}

func (s *session) startSpan(name string, attrs ...attribute.KeyValue) (context.Context, trace.Span) {
	return s.startSpanFromContext(s.ctx, name, attrs...)
}

func (s *session) finishCommand(ctx context.Context, span trace.Span, command string, startedAt time.Time, err error, reason string) {
	outcome := submissionCommandOutcome(err)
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

type metrics struct {
	activeSessions      otelmetric.Int64UpDownCounter
	commandTotal        otelmetric.Int64Counter
	commandDuration     otelmetric.Int64Histogram
	authFailures        otelmetric.Int64Counter
	acceptedMessages    otelmetric.Int64Counter
	acceptedMessageSize otelmetric.Int64Histogram
	recipientCount      otelmetric.Int64Histogram
	egressTasks         otelmetric.Int64Counter
	messageOutcomes     otelmetric.Int64Counter
}

func newMetrics(meter otelmetric.Meter) (metrics, error) {
	activeSessions, err := meter.Int64UpDownCounter(
		metricActiveSessions,
		otelmetric.WithDescription("Number of currently active SMTP submission sessions."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create active sessions counter: %w", err)
	}

	commandTotal, err := meter.Int64Counter(
		metricCommandTotal,
		otelmetric.WithDescription("Count of SMTP submission commands by command, outcome, and reason."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create command counter: %w", err)
	}

	commandDuration, err := meter.Int64Histogram(
		metricCommandDuration,
		otelmetric.WithDescription("SMTP submission command durations in milliseconds."),
		otelmetric.WithUnit("ms"),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create command duration histogram: %w", err)
	}

	authFailures, err := meter.Int64Counter(
		metricAuthFailures,
		otelmetric.WithDescription("Count of SMTP submission authentication failures."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create auth failures counter: %w", err)
	}

	acceptedMessages, err := meter.Int64Counter(
		metricAcceptedMessages,
		otelmetric.WithDescription("Count of accepted SMTP submission messages by routing outcome."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create accepted messages counter: %w", err)
	}

	acceptedMessageSize, err := meter.Int64Histogram(
		metricAcceptedMsgSize,
		otelmetric.WithDescription("Accepted SMTP submission message sizes in bytes."),
		otelmetric.WithUnit("By"),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create accepted message size histogram: %w", err)
	}

	recipientCount, err := meter.Int64Histogram(
		metricRecipientCount,
		otelmetric.WithDescription("Recipient counts for accepted SMTP submission messages."),
		otelmetric.WithUnit("{recipient}"),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create recipient count histogram: %w", err)
	}

	egressTasks, err := meter.Int64Counter(
		metricEgressTasks,
		otelmetric.WithDescription("Total egress tasks published by accepted SMTP submission messages."),
		otelmetric.WithUnit("{task}"),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create egress tasks counter: %w", err)
	}

	messageOutcomes, err := meter.Int64Counter(
		metricMessageOutcomes,
		otelmetric.WithDescription("Count of SMTP submission message outcomes by disposition and rejection reason."),
	)
	if err != nil {
		return metrics{}, fmt.Errorf("create message outcomes counter: %w", err)
	}

	return metrics{
		activeSessions:      activeSessions,
		commandTotal:        commandTotal,
		commandDuration:     commandDuration,
		authFailures:        authFailures,
		acceptedMessages:    acceptedMessages,
		acceptedMessageSize: acceptedMessageSize,
		recipientCount:      recipientCount,
		egressTasks:         egressTasks,
		messageOutcomes:     messageOutcomes,
	}, nil
}

func (m metrics) addActiveSession(ctx context.Context, delta int64) {
	if m.activeSessions == nil {
		return
	}
	m.activeSessions.Add(ctx, delta)
}

func (m metrics) recordAuthFailure(ctx context.Context, mechanism, reason string) {
	if m.authFailures == nil {
		return
	}
	m.authFailures.Add(ctx, 1, otelmetric.WithAttributes(
		attribute.String("auth_mechanism", strings.ToUpper(mechanism)),
		attribute.String("reason", reason),
	))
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

func (m metrics) recordAcceptedMessage(
	ctx context.Context,
	streamType string,
	disposition string,
	terminalAction string,
	usedListenerDefault bool,
	recipientCount int,
	egressTaskCount int,
	messageBytes int64,
) {
	attrs := make([]attribute.KeyValue, 0, 4)
	if streamType != "" {
		attrs = append(attrs, attribute.String("listener_stream_type", streamType))
	}
	if disposition != "" {
		attrs = append(attrs, attribute.String("disposition", disposition))
	}
	if terminalAction != "" {
		attrs = append(attrs, attribute.String("terminal_action", terminalAction))
	}
	attrs = append(attrs, attribute.Bool("used_listener_default", usedListenerDefault))

	if m.acceptedMessages != nil {
		m.acceptedMessages.Add(ctx, 1, otelmetric.WithAttributes(attrs...))
	}
	if m.acceptedMessageSize != nil {
		m.acceptedMessageSize.Record(ctx, messageBytes, otelmetric.WithAttributes(attrs...))
	}
	if m.recipientCount != nil {
		m.recipientCount.Record(ctx, int64(recipientCount), otelmetric.WithAttributes(attrs...))
	}
	if m.egressTasks != nil && egressTaskCount > 0 {
		m.egressTasks.Add(ctx, int64(egressTaskCount), otelmetric.WithAttributes(attrs...))
	}
}

func (m metrics) recordMessageOutcome(ctx context.Context, streamType, disposition, terminalAction string, usedListenerDefault bool, reason string) {
	if m.messageOutcomes == nil {
		return
	}

	attrs := make([]attribute.KeyValue, 0, 5)
	if streamType != "" {
		attrs = append(attrs, attribute.String("listener_stream_type", streamType))
	}
	if disposition != "" {
		attrs = append(attrs, attribute.String("disposition", disposition))
	}
	if terminalAction != "" {
		attrs = append(attrs, attribute.String("terminal_action", terminalAction))
	}
	attrs = append(attrs, attribute.Bool("used_listener_default", usedListenerDefault))
	if reason != "" {
		attrs = append(attrs, attribute.String("reason", reason))
	}

	m.messageOutcomes.Add(ctx, 1, otelmetric.WithAttributes(attrs...))
}

func authFailureReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, errInvalidCredentials):
		return "invalid_credentials"
	case errors.Is(err, errAmbiguousCredentials):
		return "ambiguous_credentials"
	default:
		return "backend_error"
	}
}

func submissionCommandReason(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ravenserver.ErrTLSRequired):
		return "tls_required"
	case errors.Is(err, ravenserver.ErrAuthRequired):
		return "auth_required"
	case errors.Is(err, errInvalidCredentials):
		return "invalid_credentials"
	case errors.Is(err, errAmbiguousCredentials):
		return "ambiguous_credentials"
	default:
		return "error"
	}
}

func submissionCommandOutcome(err error) string {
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
	case errors.Is(err, ravenserver.ErrTLSRequired), errors.Is(err, ravenserver.ErrAuthRequired), errors.Is(err, errInvalidCredentials), errors.Is(err, errAmbiguousCredentials):
		return "rejected"
	default:
		return "error"
	}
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
