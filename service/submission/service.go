// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"corbie.sh/accept"
	routingruntime "corbie.sh/routing/runtime"

	"uuid"

	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/synqronlabs/raven/mail"
	"github.com/synqronlabs/raven/sasl"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/credentials"
	"corbie.sh/mail/mailaddr"
	mailnotify "corbie.sh/notify"
	db "corbie.sh/store/postgres/gen"
	dbclone "corbie.sh/store/postgres/rowclone"
	"corbie.sh/telemetry"
	"corbie.sh/tlsreload"
)

const (
	instrumentationName     = "corbie.sh/service/submission"
	listenerType            = "submission"
	deliveryByMinSeconds    = 300
	maxSubmissionRecipients = 100
	// maxSubmissionRcptCommands bounds RCPT TO commands per transaction, repeats included. Raven
	// counts every accepted command, so it is set above maxSubmissionRecipients, which Rcpt
	// enforces on distinct recipients.
	maxSubmissionRcptCommands = 4 * maxSubmissionRecipients
	metricActiveSessions      = "corbie.smtp_submission.active_sessions"
	metricCommandTotal        = "corbie.smtp_submission.commands"
	metricCommandDuration     = "corbie.smtp_submission.command_duration"
	metricAuthFailures        = "corbie.smtp_submission.auth_failures"
	metricAcceptedMessages    = "corbie.smtp_submission.accepted_messages"
	metricAcceptedMsgSize     = "corbie.smtp_submission.accepted_message_size"
	metricRecipientCount      = "corbie.smtp_submission.recipient_count"
	metricEgressTasks         = "corbie.smtp_submission.egress_tasks"
	metricMessageOutcomes     = "corbie.smtp_submission.message_outcomes"
)

var (
	errInvalidCredentials   = errors.New("invalid credentials")
	errAmbiguousCredentials = errors.New("ambiguous credentials")
)

// Service hosts the Raven-backed SMTP submission listener and the HTTPS endpoint that submits
// through it.
type Service struct {
	logger             *slog.Logger
	server             *ravenserver.Server
	https              *httpsEndpoint
	addr               string
	domain             string
	sourceAbuse        *sourceAbuseControls
	reputationThrottle *reputationThrottle
	tlsReloader        *tlsreload.Reloader
	// trustedProxies are the proxies whose PROXY header names the client on the public listeners.
	trustedProxies []netip.Prefix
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

// Options are what the submission service is built from.
type Options struct {
	Logger    *slog.Logger
	Bootstrap *config.Bootstrap
	Secrets   config.SecretProvider
	Queries   db.Querier
	Messaging *messaging.Client
	Listener  config.SMTPSubmission
	// Acceptance is required.
	Acceptance Acceptance
	// Scripts evaluates listener routing scripts; without it every message defers with 451.
	Scripts       *routingruntime.Runtime
	Notifications mailnotify.ProducerOptions
}

func (opts Options) validate() error {
	switch {
	case opts.Bootstrap == nil:
		return fmt.Errorf("smtp submission: bootstrap config is nil")
	case opts.Secrets == nil:
		return fmt.Errorf("smtp submission: secret provider is nil")
	case opts.Queries == nil:
		return fmt.Errorf("smtp submission: database queries are nil")
	case opts.Messaging == nil:
		return fmt.Errorf("smtp submission: messaging client is nil")
	case opts.Acceptance.Acceptor == nil:
		return fmt.Errorf("smtp submission: acceptor is nil")
	}
	return nil
}

// New constructs the STARTTLS submission service, which authenticates callers against
// workspace-scoped listener credentials in the primary database.
func New(ctx context.Context, opts Options) (*Service, error) {
	if err := opts.validate(); err != nil {
		return nil, err
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("component", "smtp_submission")

	cachedQueries := newCachedSubmissionStore(opts.Queries)
	auth, err := newAuthVerifier(cachedQueries)
	if err != nil {
		return nil, fmt.Errorf("smtp submission: auth verifier: %w", err)
	}
	tracer := otel.Tracer(instrumentationName)
	resolvedListenerCfg, err := config.ResolveSMTPSubmission(opts.Listener)
	if err != nil {
		return nil, fmt.Errorf("smtp submission: listener config: %w", err)
	}
	guards, err := openGuards(ctx, resolvedListenerCfg, cachedQueries)
	if err != nil {
		return nil, err
	}
	tlsReloader, err := newTLSReloader(ctx, resolvedListenerCfg, opts.Secrets, logger, tracer)
	if err != nil {
		guards.close()
		return nil, fmt.Errorf("smtp submission: tls config: %w", err)
	}
	acceptCfg, err := config.ResolveAccept(opts.Acceptance.Config)
	if err != nil {
		tlsReloader.Close()
		guards.close()
		return nil, fmt.Errorf("smtp submission: accept config: %w", err)
	}

	service, err := newService(serviceParts{
		logger:             logger,
		listenerCfg:        resolvedListenerCfg,
		tlsConfig:          tlsReloader.TLSConfig(),
		auth:               auth,
		scratch:            scratchSpace{dir: acceptCfg.Scratch.Dir, capacity: accept.NewCapacity(acceptCfg.MaxSessions, acceptCfg.Scratch.MaxBytes)},
		rules:              cachedQueries,
		egressPublisher:    newEgressTaskPublisher(opts.Messaging, cachedQueries, opts.Acceptance.Acceptor),
		sourceAbuse:        guards.sourceAbuse,
		reputationThrottle: guards.reputationThrottle,
		tracer:             tracer,
		scripts:            scriptRouterOrNil(opts.Scripts),
		notifications:      opts.Notifications,
	})
	if err != nil {
		tlsReloader.Close()
		guards.close()
		return nil, err
	}
	service.tlsReloader = tlsReloader
	tlsReloader.Start(ctx)
	return service, nil
}

// guards are the source-abuse controls and the reputation throttle, which hold resources until
// closed.
type guards struct {
	sourceAbuse        *sourceAbuseControls
	reputationThrottle *reputationThrottle
}

func openGuards(ctx context.Context, cfg config.SMTPSubmission, queries *cachedSubmissionStore) (guards, error) {
	sourceAbuse, err := newSourceAbuseControlsFromConfig(ctx, cfg.SourceAbuse)
	if err != nil {
		return guards{}, fmt.Errorf("smtp submission: source abuse controls: %w", err)
	}
	reputationThrottle, err := newReputationThrottleFromConfig(ctx, cfg.ReputationThrottle, queries)
	if err != nil {
		sourceAbuse.Close()
		return guards{}, err
	}
	return guards{sourceAbuse: sourceAbuse, reputationThrottle: reputationThrottle}, nil
}

func (g guards) close() {
	g.sourceAbuse.Close()
	if g.reputationThrottle != nil {
		g.reputationThrottle.Close()
	}
}

// newTLSReloader loads the listener's certificate from its secret and keeps it current.
func newTLSReloader(ctx context.Context, cfg config.SMTPSubmission, secrets config.SecretProvider, logger *slog.Logger, tracer trace.Tracer) (*tlsreload.Reloader, error) {
	return tlsreload.New(ctx, tlsreload.Options{
		Hostname:        cfg.Domain,
		RefreshInterval: time.Duration(cfg.TLS.RefreshIntervalSeconds) * time.Second,
		LoadSecret: func(ctx context.Context) (map[string]any, error) {
			secretData, err := config.ReadTLSSecret(ctx, secrets, "smtp-submission", cfg.TLS.SecretPath)
			if err != nil {
				return nil, fmt.Errorf("read tls secret %q: %w", cfg.TLS.SecretPath, err)
			}
			return secretData, nil
		},
		Logger: logger.With("component", "tls_certificate"),
		Tracer: tracer,
	})
}

// scriptRouterOrNil keeps a nil runtime a nil interface, so the DATA path
// defers instead of calling a nil evaluator.
func scriptRouterOrNil(runtime *routingruntime.Runtime) scriptRouter {
	if runtime == nil {
		return nil
	}
	return runtime
}

// serviceParts are what newService assembles; New builds them from configuration and tests
// supply their own.
type serviceParts struct {
	logger             *slog.Logger
	listenerCfg        config.SMTPSubmission
	tlsConfig          *tls.Config
	auth               authVerifier
	scratch            scratchSpace
	rules              ruleStore
	egressPublisher    *egressTaskPublisher
	sourceAbuse        *sourceAbuseControls
	reputationThrottle *reputationThrottle
	tracer             trace.Tracer
	scripts            scriptRouter
	notifications      mailnotify.ProducerOptions
}

func newService(p serviceParts) (*Service, error) {
	if err := p.validate(); err != nil {
		return nil, err
	}
	logger, tracer := p.logger, p.tracer
	if logger == nil {
		logger = slog.Default()
	}
	if tracer == nil {
		tracer = otel.Tracer(instrumentationName)
	}

	resolvedScratchDir, err := ensureScratchRoot(p.scratch.dir)
	if err != nil {
		return nil, fmt.Errorf("smtp submission: scratch directory: %w", err)
	}

	resolvedCfg, err := config.ResolveSMTPSubmission(p.listenerCfg)
	if err != nil {
		return nil, fmt.Errorf("smtp submission: listener config: %w", err)
	}

	metrics, err := newMetrics(otel.Meter(instrumentationName))
	if err != nil {
		return nil, fmt.Errorf("smtp submission: metrics: %w", err)
	}
	abuseControls, _ := p.rules.(abuseControlStore)
	tenantState, _ := p.rules.(tenantSuspensionStore)

	b := &backend{
		logger:             logger,
		tracer:             tracer,
		domain:             resolvedCfg.Domain,
		auth:               p.auth,
		scratchDir:         resolvedScratchDir,
		capacity:           p.scratch.capacity,
		rules:              p.rules,
		evaluator:          p.scripts,
		metrics:            metrics,
		egressPublisher:    p.egressPublisher,
		notifications:      p.notifications,
		sourceAbuse:        p.sourceAbuse,
		reputationThrottle: p.reputationThrottle,
		abuseControls:      abuseControls,
		tenantState:        tenantState,
		connections:        make(map[*ravenserver.Conn]*connectionAuthState),
	}
	return &Service{
		logger:             logger,
		server:             newServer(b, resolvedCfg, p.tlsConfig, logger),
		https:              newHTTPSEndpoint(logger, resolvedCfg.Domain, p.tlsConfig),
		trustedProxies:     resolvedCfg.ProxyProtocol.Proxies,
		addr:               resolvedCfg.Addr,
		domain:             resolvedCfg.Domain,
		sourceAbuse:        p.sourceAbuse,
		reputationThrottle: p.reputationThrottle,
	}, nil
}

func (p serviceParts) validate() error {
	switch {
	case p.auth == nil:
		return fmt.Errorf("smtp submission: auth verifier is nil")
	case p.rules == nil:
		return fmt.Errorf("smtp submission: rule store is nil")
	case p.egressPublisher == nil:
		return fmt.Errorf("smtp submission: egress publisher is nil")
	case p.tlsConfig == nil:
		return fmt.Errorf("smtp submission: tls config is nil")
	}
	return nil
}

// newServer is the SMTP server for b, with the submission listener's protocol settings.
func newServer(b *backend, resolvedCfg config.SMTPSubmission, tlsConfig *tls.Config, logger *slog.Logger) *ravenserver.Server {
	return ravenserver.NewServer(b, ravenserver.ServerConfig{
		Domain:               resolvedCfg.Domain,
		Addr:                 resolvedCfg.Addr,
		TLSConfig:            tlsConfig,
		MaxRecipients:        maxSubmissionRcptCommands,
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
	if _, err := scratch.accept(ctx, s.egressPublisher.acceptor, input.acceptedAt, nil); err != nil {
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
		body, err := s.notifications.Builder.BuildStoredAcceptancePayload(acceptedEventMessage(task, s.from), headers, 1, acceptedAt, false)
		if err != nil {
			s.logger.WarnContext(ctx, "failed to encode submission acceptance notification", "err", err)
			continue
		}
		if err := s.notifications.Publisher.Publish(ctx, metadata.GetTenantId(), metadata.GetListenerId(), mailnotify.KindAccepted, metadata.GetTaskId(), body); err != nil {
			s.logger.WarnContext(ctx, "failed to publish submission acceptance notification", "err", err)
		}
	}
}

// acceptedEventMessage is the record task's accepted event is built from. By then the accept path
// may have pointed the task's reverse path at its feedback bounce address; the event reports
// mailFrom, the client's MAIL FROM, and the rewritten address as the return path.
func acceptedEventMessage(task *events.SmtpEgressTask, mailFrom string) *events.AcceptedMessage {
	payload := proto.CloneOf(task.GetPayload())
	returnPath := ""
	if env := payload.GetEnvelope(); env != nil {
		if env.GetMailFrom() != mailFrom {
			returnPath = env.GetMailFrom()
		}
		env.MailFrom = mailFrom
	}
	return &events.AcceptedMessage{Metadata: task.GetMetadata(), Payload: payload, ReturnPath: returnPath}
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

// ListenAndServe serves SMTP on the configured address and HTTPS on httpsAddr. It blocks until ctx
// is cancelled or either listener fails, and then stops both.
func (s *Service) ListenAndServe(ctx context.Context) error {
	s.logger.Info("starting smtp submission listener", "addr", s.addr, "https_addr", httpsAddr, "domain", s.domain)
	listenConfig := &net.ListenConfig{}
	smtpListener, err := listenConfig.Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", s.addr, err)
	}
	defer func() { _ = smtpListener.Close() }()
	httpsListener, err := listenConfig.Listen(ctx, "tcp", httpsAddr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", httpsAddr, err)
	}
	defer func() { _ = httpsListener.Close() }()

	if err := s.serveBoth(ctx, smtpListener, httpsListener); err != nil {
		return fmt.Errorf("listen and serve: %w", err)
	}
	return nil
}

// serveBoth runs the SMTP and HTTPS listeners until the first one returns, then stops the other
// and reports the first result.
func (s *Service) serveBoth(ctx context.Context, smtpListener, httpsListener net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 2)
	go func() { done <- s.Serve(ctx, smtpListener) }()
	go func() { done <- s.ServeHTTPS(ctx, httpsListener) }()
	first := <-done
	cancel()
	if second := <-done; first == nil {
		return second
	}
	return first
}

// ServeHTTPS answers the HTTPS endpoint on listener until ctx is cancelled. Its submissions reach
// the SMTP server through an in-memory listener with the same source admission as Serve.
func (s *Service) ServeHTTPS(ctx context.Context, listener net.Listener) error {
	admission := &sourceAdmissionListener{
		Listener: s.https.pipe,
		ctx:      ctx,
		controls: s.sourceAbuse,
		logger:   s.logger,
	}
	smtpDone := make(chan error, 1)
	go func() { smtpDone <- s.server.Serve(ctx, admission) }()
	err := s.https.serve(ctx, withProxyProtocol(listener, s.trustedProxies))
	_ = s.https.pipe.Close()
	// The in-memory listener ends by being closed; anything else is worth a line in the log.
	if smtpErr := <-smtpDone; smtpErr != nil && !errors.Is(smtpErr, net.ErrClosed) && !errors.Is(smtpErr, ravenserver.ErrServerClosed) {
		s.logger.Warn("https submission relay listener stopped", "err", smtpErr)
	}
	return err
}

// Serve applies connection admission before handing accepted connections to Raven.
func (s *Service) Serve(ctx context.Context, listener net.Listener) error {
	admission := &sourceAdmissionListener{
		Listener: withProxyProtocol(listener, s.trustedProxies),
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
	sessionID := uuid.New().String()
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
	ctx, span := s.startSpan("smtp.submission.mail", telemetry.MailboxSpanAttributes("corbie.smtp.mail_from", from)...)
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
	nullReversePath := isNullReversePath(from)
	if nullReversePath {
		// RFC 6409 section 3.2: a null reverse path is no reason to reject. The From header
		// is still authorized at DATA, and its domain signs the message.
		from = ""
	} else if parsedFrom, err := mailaddr.ParseEnvelope(from); err != nil {
		senderErr = fmt.Errorf("parse MAIL FROM address: %w", err)
	} else {
		verifiedDomain, senderErr = s.resolveVerifiedSendingDomain(ctx, parsedFrom.Domain)
	}
	if senderErr != nil {
		commandReason = sendingDomainRejectionReason(senderErr)
		return s.refuseSender(ctx, span, from, commandReason, senderErr)
	}
	span.SetAttributes(
		attribute.String("corbie.smtp.verified_sending_domain", verifiedDomain.DomainName),
		attribute.Bool("corbie.smtp.null_reverse_path", nullReversePath),
	)

	s.startTransaction(from, opts)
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

// refuseSender answers a MAIL FROM whose domain is not a verified domain granted to the
// listener: permanently, unless the lookup itself failed.
func (s *session) refuseSender(ctx context.Context, span trace.Span, from, reason string, senderErr error) error {
	smtpCode := 550
	enhancedCode := ravenserver.EnhancedCode{5, 7, 1}
	message := "MAIL FROM must use a verified domain granted to this submission listener"
	if errors.Is(senderErr, errSendingDomainLookup) {
		smtpCode = 451
		enhancedCode = ravenserver.EnhancedCode{4, 3, 0}
		message = "unable to verify MAIL FROM domain authorization"
	}
	recordSpanError(span, senderErr)
	s.span.AddEvent("smtp submission command rejected", trace.WithAttributes(
		attribute.String("corbie.smtp.command", "MAIL"),
		attribute.String("corbie.smtp.rejection_reason", reason),
	))
	telemetry.LoggerWithTrace(s.logger, ctx).Warn(
		"rejected smtp submission command",
		telemetry.AppendMailboxFields([]any{
			"command", "MAIL",
			"reason", reason,
			"err", senderErr,
		}, "mail_from", from)...,
	)
	return &ravenserver.SMTPError{
		Code:         smtpCode,
		EnhancedCode: enhancedCode,
		Message:      message,
	}
}

// startTransaction begins a mail transaction from the accepted sender with MAIL's parameters.
func (s *session) startTransaction(from string, opts *ravenserver.MailOptions) {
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
}

// Rcpt implements the Rcpt control-plane operation for the calling tenant.
func (s *session) Rcpt(to string, _ *ravenserver.RcptOptions) (resultErr error) {
	ctx, span := s.startSpan("smtp.submission.rcpt", telemetry.MailboxSpanAttributes("corbie.smtp.recipient", to)...)
	commandStartedAt := time.Now()
	commandReason := ""
	defer func() {
		s.finishCommand(ctx, span, "RCPT", commandStartedAt, resultErr, commandReason)
	}()

	if err := s.checkAuth(ctx, "RCPT"); err != nil {
		commandReason = submissionCommandReason(err)
		return err
	}
	if slices.Contains(s.to, to) {
		telemetry.LoggerWithTrace(s.logger, ctx).Debug("smtp repeated recipient ignored", "recipient_count", len(s.to))
		return nil
	}
	if len(s.to) >= maxSubmissionRecipients {
		commandReason = "too_many_recipients"
		return ravenserver.ErrTooManyRecipients
	}
	s.to = append(s.to, to)
	telemetry.LoggerWithTrace(s.logger, ctx).Debug("smtp recipient accepted", "recipient_count", len(s.to))
	return nil
}

// Data is Raven's completed-message handler for both DATA and the final BDAT chunk.
// Rejections from either SMTP transfer mode therefore share rejectDataMessage.
func (s *session) Data(headers ravenserver.MessageHeaders, body io.Reader) (resultErr error) {
	r, ctx := s.newSubmissionRun(int64(len(headers)))
	defer r.finish(ctx, &resultErr)

	if err := r.prepareEnvelope(ctx, headers); err != nil {
		return err
	}
	if err := r.spoolBody(ctx, body); err != nil {
		return err
	}
	defer os.Remove(r.bodyPath) //nolint:errcheck
	defer s.capacity.FreeScratch(r.bodyBytes)
	if err := r.resolveRoute(ctx); err != nil {
		return err
	}
	if done, err := r.rejectRouted(ctx); done || err != nil {
		return err
	}
	if err := r.finishEnvelope(ctx); err != nil {
		return err
	}
	defer r.release(ctx)
	if err := r.prepareCopy(ctx); err != nil {
		return err
	}
	defer r.scratch.remove()
	defer s.capacity.FreeScratch(r.scratch.size)
	if err := r.queueTasks(ctx); err != nil {
		return err
	}
	if err := r.publishAcceptance(ctx); err != nil {
		return err
	}
	return r.record(ctx)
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
		if s.tenantID != uuid.Nil() {
			s.span.SetAttributes(attribute.String("corbie.smtp.tenant_id", s.tenantID.String()))
		}
		if s.listener.ID != uuid.Nil() {
			s.span.SetAttributes(
				attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
				attribute.String("corbie.smtp.listener_type", s.listener.ListenerType),
				attribute.String("corbie.smtp.listener_stream_type", s.listener.StreamType),
			)
		}
		if authIdentity := s.conn.AuthIdentity(); authIdentity != "" {
			s.span.SetAttributes(attribute.String("corbie.smtp.auth_identity_hash", telemetry.HashLogValue(authIdentity)))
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
	return binding.tenantID != uuid.Nil() &&
		binding.listener.ID != uuid.Nil() &&
		binding.listener.TenantID == binding.tenantID &&
		binding.listener.ListenerType == listenerType
}

func (s *session) checkOutboundAbusePause(ctx context.Context) error {
	if s.abuseControls == nil || s.tenantID == uuid.Nil() {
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
	// (docs/design/delivery.md, "Changed from mxRaven").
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
	if s.tenantState == nil || s.tenantID == uuid.Nil() {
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

// databaseAuthVerifier checks submission credentials against the listener credentials in the
// database. A nil cache, as in the zero value, verifies every attempt.
type databaseAuthVerifier struct {
	queries authStore
	cache   *authResultCache
}

// authCacheDigestKeySize is the length of the HMAC key that derives password digests.
const authCacheDigestKeySize = 32

// authResultCache holds successful verifications for submissionAuthResultTTL, keyed by the
// authentication ID and an HMAC-SHA256 of the password under a random key drawn when the cache is
// built. The digest key lives only in memory and is never logged, so a digest read out of the
// process cannot be brute-forced offline.
type authResultCache struct {
	digestKey []byte
	entries   *expirable.LRU[authCacheKey, authResult]
}

type authCacheKey struct {
	authID         string
	passwordDigest [sha256.Size]byte
}

func newAuthVerifier(queries authStore) (authVerifier, error) {
	cache, err := newAuthResultCache()
	if err != nil {
		return nil, err
	}
	return databaseAuthVerifier{queries: queries, cache: cache}, nil
}

func newAuthResultCache() (*authResultCache, error) {
	digestKey := make([]byte, authCacheDigestKeySize)
	if _, err := rand.Read(digestKey); err != nil {
		return nil, fmt.Errorf("generating auth cache digest key: %w", err)
	}
	return &authResultCache{
		digestKey: digestKey,
		entries:   expirable.NewLRU[authCacheKey, authResult](submissionAuthResultCacheSize, nil, submissionAuthResultTTL),
	}, nil
}

// key derives the cache key for one credential. A cache without a digest key was not built by
// newAuthResultCache, and panics here rather than fall back to an unkeyed digest.
func (c *authResultCache) key(authID, password string) authCacheKey {
	if len(c.digestKey) == 0 {
		panic("smtp submission: auth result cache has no digest key")
	}
	mac := hmac.New(sha256.New, c.digestKey)
	mac.Write([]byte(password))
	key := authCacheKey{authID: authID}
	mac.Sum(key.passwordDigest[:0])
	return key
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

	var cacheKey authCacheKey
	if a.cache != nil {
		cacheKey = a.cache.key(creds.AuthenticationID, creds.Password)
		if cached, ok := a.cache.entries.Get(cacheKey); ok {
			return cloneAuthResult(cached), nil
		}
	}

	candidates, err := a.queries.ListListenerCredentialsByUsername(ctx, creds.AuthenticationID)
	if err != nil {
		return result, fmt.Errorf("listing listener credentials for prefix %q: %w", creds.AuthenticationID, err)
	}

	matches, verifyErr := matchCredentials(creds.Password, candidates)
	switch len(matches) {
	case 0:
		if verifyErr != nil && len(candidates) > 0 {
			return result, verifyErr
		}
		return result, errInvalidCredentials
	case 1:
		result, err = a.bind(ctx, matches[0])
		if err != nil {
			return authResult{}, err
		}
		if a.cache != nil {
			a.cache.entries.Add(cacheKey, cloneAuthResult(result))
		}
		return result, nil
	default:
		return result, errAmbiguousCredentials
	}
}

// matchCredentials returns the candidates whose hash password matches, and the last error a hash
// check returned.
func matchCredentials(password string, candidates []db.ListenerCredential) ([]db.ListenerCredential, error) {
	matches := make([]db.ListenerCredential, 0, 1)
	var verifyErr error
	for _, candidate := range candidates {
		ok, err := credentials.Verify(password, candidate.SecretHash)
		if err != nil {
			verifyErr = fmt.Errorf("verifying listener credential hash for listener %s: %w", candidate.ListenerID, err)
			continue
		}
		if ok {
			matches = append(matches, candidate)
		}
	}
	return matches, verifyErr
}

// bind loads the matched credential's listener and checks it is a submission listener of the
// credential's own tenant.
func (a databaseAuthVerifier) bind(ctx context.Context, matched db.ListenerCredential) (authResult, error) {
	listener, err := a.queries.GetListener(ctx, matched.ListenerID)
	if err != nil {
		return authResult{}, fmt.Errorf("loading listener %s: %w", matched.ListenerID, err)
	}
	if listener.ListenerType != listenerType {
		return authResult{}, fmt.Errorf("listener %s has type %q", listener.ID, listener.ListenerType)
	}
	if listener.TenantID != matched.TenantID {
		return authResult{}, fmt.Errorf("listener %s tenant %s does not match listener credential tenant %s", listener.ID, listener.TenantID, matched.TenantID)
	}
	return authResult{tenantID: matched.TenantID, listener: listener}, nil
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

	var authcid string
	if creds != nil {
		authcid = creds.AuthenticationID
	}
	if authcid != "" {
		span.SetAttributes(attribute.String("corbie.smtp.authcid_hash", telemetry.HashLogValue(authcid)))
	}
	if refusal := s.authenticate(ctx, creds); refusal != nil {
		commandReason = refusal.reason
		s.recordAuthRefusal(ctx, span, mechanism, authcid, refusal)
		return refusal.response
	}
	s.recordAuthSuccess(ctx, span, mechanism, creds.Identity())
	return nil
}

// authRefusal is why AUTH failed: the reason for metrics and logs, the cause, and the response
// the client gets.
type authRefusal struct {
	reason   string
	cause    error
	response error
}

// authenticate checks the source and the credentials and binds the session to the tenant and
// listener they resolve to. Only invalid or ambiguous credentials reach the client as such; every
// other failure is a temporary error.
func (s *session) authenticate(ctx context.Context, creds *sasl.Credentials) *authRefusal {
	sourceIP := telemetry.HostFromAddr(remoteAddr(s.conn))
	if s.sourceAbuse != nil {
		locked, lockErr := s.sourceAbuse.AuthLocked(ctx, sourceIP)
		if lockErr != nil {
			return &authRefusal{"source_abuse_backend_error", lockErr, smtpSourceAuthError()}
		}
		if locked {
			return &authRefusal{"source_locked", errors.New("source temporarily locked after authentication failures"), smtpSourceAuthError()}
		}
	}

	resolvedAuth, err := s.auth.Verify(ctx, creds)
	if err != nil {
		return s.credentialsRefused(ctx, sourceIP, err)
	}

	s.tenantID = resolvedAuth.tenantID
	s.listener = resolvedAuth.listener
	if !validAuthBinding(resolvedAuth) {
		return &authRefusal{"invalid_listener_binding", errors.New("authentication resolved an invalid tenant/listener binding"), smtpSourceAuthError()}
	}
	if s.connectionState == nil {
		return &authRefusal{"missing_connection_state", errors.New("smtp connection authentication state is unavailable"), smtpSourceAuthError()}
	}
	s.connectionState.store(resolvedAuth)
	if s.tenantID != uuid.Nil() {
		s.logger = s.logger.With("tenant_id", s.tenantID.String())
	}
	if s.listener.ID != uuid.Nil() {
		s.logger = s.logger.With(
			"listener_id", s.listener.ID.String(),
			"listener_type", s.listener.ListenerType,
			"listener_stream_type", s.listener.StreamType,
		)
	}
	return nil
}

// credentialsRefused counts invalid or ambiguous credentials against the source, which a lockout
// can then refuse; any other verification error is a temporary failure.
func (s *session) credentialsRefused(ctx context.Context, sourceIP string, err error) *authRefusal {
	reason := authFailureReason(err)
	if !errors.Is(err, errInvalidCredentials) && !errors.Is(err, errAmbiguousCredentials) {
		return &authRefusal{reason, err, smtpSourceAuthError()}
	}
	if s.sourceAbuse != nil {
		locked, limitErr := s.sourceAbuse.RecordAuthFailure(ctx, sourceIP)
		if limitErr != nil {
			return &authRefusal{"source_abuse_backend_error", limitErr, smtpSourceAuthError()}
		}
		if locked {
			return &authRefusal{"source_locked", err, smtpSourceAuthError()}
		}
	}
	return &authRefusal{reason, err, err}
}

func (s *session) recordAuthRefusal(ctx context.Context, span trace.Span, mechanism, authcid string, refusal *authRefusal) {
	s.metrics.recordAuthFailure(ctx, mechanism, refusal.reason)
	recordSpanError(span, refusal.cause)
	s.span.AddEvent("smtp auth failed", trace.WithAttributes(
		attribute.String("corbie.smtp.auth_mechanism", mechanism),
		attribute.String("corbie.smtp.authcid_hash", telemetry.HashLogValue(authcid)),
	))
	logFields := telemetry.AppendHashedField([]any{
		"auth_mechanism", mechanism,
		"reason", refusal.reason,
		"err", refusal.cause,
	}, "authcid_hash", authcid)
	telemetry.LoggerWithTrace(s.logger, ctx).Warn("smtp auth failed", logFields...)
}

func (s *session) recordAuthSuccess(ctx context.Context, span trace.Span, mechanism, authIdentity string) {
	binding := []attribute.KeyValue{
		attribute.String("corbie.smtp.tenant_id", s.tenantID.String()),
		attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
		attribute.String("corbie.smtp.listener_type", s.listener.ListenerType),
		attribute.String("corbie.smtp.listener_stream_type", s.listener.StreamType),
	}
	if authIdentity != "" {
		span.SetAttributes(attribute.String("corbie.smtp.auth_identity_hash", telemetry.HashLogValue(authIdentity)))
	}
	span.SetAttributes(binding...)
	s.span.SetAttributes(attribute.Bool("corbie.smtp.authenticated", true))
	s.span.SetAttributes(binding...)
	if authIdentity != "" {
		s.span.SetAttributes(attribute.String("corbie.smtp.auth_identity_hash", telemetry.HashLogValue(authIdentity)))
	}
	s.span.AddEvent("smtp auth succeeded", trace.WithAttributes(
		attribute.String("corbie.smtp.auth_mechanism", mechanism),
		attribute.String("corbie.smtp.auth_identity_hash", telemetry.HashLogValue(authIdentity)),
		attribute.String("corbie.smtp.tenant_id", s.tenantID.String()),
		attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
	))
	logFields := telemetry.AppendHashedField([]any{
		"auth_mechanism", mechanism,
	}, "auth_identity_hash", authIdentity)
	telemetry.LoggerWithTrace(s.logger, ctx).Debug("smtp auth succeeded", logFields...)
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
	if s.tenantID != uuid.Nil() {
		baseAttrs = append(baseAttrs, attribute.String("corbie.smtp.tenant_id", s.tenantID.String()))
	}
	if s.listener.ID != uuid.Nil() {
		baseAttrs = append(baseAttrs,
			attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
			attribute.String("corbie.smtp.listener_type", s.listener.ListenerType),
			attribute.String("corbie.smtp.listener_stream_type", s.listener.StreamType),
		)
	}
	if s.conn != nil {
		if authIdentity := s.conn.AuthIdentity(); authIdentity != "" {
			baseAttrs = append(baseAttrs, attribute.String("corbie.smtp.auth_identity_hash", telemetry.HashLogValue(authIdentity)))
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
	commandDuration     otelmetric.Float64Histogram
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

	commandDuration, err := meter.Float64Histogram(
		metricCommandDuration,
		otelmetric.WithDescription("SMTP submission command durations in seconds."),
		otelmetric.WithUnit("s"),
		telemetry.FastDuration(),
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

	m := metrics{
		activeSessions:  activeSessions,
		commandTotal:    commandTotal,
		commandDuration: commandDuration,
		authFailures:    authFailures,
	}
	if err := addMessageMetrics(meter, &m); err != nil {
		return metrics{}, err
	}
	return m, nil
}

// addMessageMetrics creates the instruments that describe accepted messages.
func addMessageMetrics(meter otelmetric.Meter, m *metrics) error {
	acceptedMessages, err := meter.Int64Counter(
		metricAcceptedMessages,
		otelmetric.WithDescription("Count of accepted SMTP submission messages by routing outcome."),
	)
	if err != nil {
		return fmt.Errorf("create accepted messages counter: %w", err)
	}

	acceptedMessageSize, err := meter.Int64Histogram(
		metricAcceptedMsgSize,
		otelmetric.WithDescription("Accepted SMTP submission message sizes in bytes."),
		otelmetric.WithUnit("By"),
		telemetry.Size(),
	)
	if err != nil {
		return fmt.Errorf("create accepted message size histogram: %w", err)
	}

	recipientCount, err := meter.Int64Histogram(
		metricRecipientCount,
		otelmetric.WithDescription("Recipient counts for accepted SMTP submission messages."),
		otelmetric.WithUnit("{recipient}"),
		telemetry.Count(),
	)
	if err != nil {
		return fmt.Errorf("create recipient count histogram: %w", err)
	}

	egressTasks, err := meter.Int64Counter(
		metricEgressTasks,
		otelmetric.WithDescription("Total egress tasks published by accepted SMTP submission messages."),
		otelmetric.WithUnit("{task}"),
	)
	if err != nil {
		return fmt.Errorf("create egress tasks counter: %w", err)
	}

	messageOutcomes, err := meter.Int64Counter(
		metricMessageOutcomes,
		otelmetric.WithDescription("Count of SMTP submission message outcomes by disposition and rejection reason."),
	)
	if err != nil {
		return fmt.Errorf("create message outcomes counter: %w", err)
	}

	m.acceptedMessages = acceptedMessages
	m.acceptedMessageSize = acceptedMessageSize
	m.recipientCount = recipientCount
	m.egressTasks = egressTasks
	m.messageOutcomes = messageOutcomes
	return nil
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
		m.commandDuration.Record(ctx, duration.Seconds(), otelmetric.WithAttributes(attrs...))
	}
}

// acceptedMessage is what the acceptance metrics record about one accepted message.
type acceptedMessage struct {
	streamType          string
	disposition         string
	terminalAction      string
	usedListenerDefault bool
	recipients          int
	egressTasks         int
	bytes               int64
}

func (m metrics) recordAcceptedMessage(ctx context.Context, accepted acceptedMessage) {
	attrs := make([]attribute.KeyValue, 0, 4)
	if accepted.streamType != "" {
		attrs = append(attrs, attribute.String("listener_stream_type", accepted.streamType))
	}
	if accepted.disposition != "" {
		attrs = append(attrs, attribute.String("disposition", accepted.disposition))
	}
	if accepted.terminalAction != "" {
		attrs = append(attrs, attribute.String("terminal_action", accepted.terminalAction))
	}
	attrs = append(attrs, attribute.Bool("used_listener_default", accepted.usedListenerDefault))

	if m.acceptedMessages != nil {
		m.acceptedMessages.Add(ctx, 1, otelmetric.WithAttributes(attrs...))
	}
	if m.acceptedMessageSize != nil {
		m.acceptedMessageSize.Record(ctx, accepted.bytes, otelmetric.WithAttributes(attrs...))
	}
	if m.recipientCount != nil {
		m.recipientCount.Record(ctx, int64(accepted.recipients), otelmetric.WithAttributes(attrs...))
	}
	if m.egressTasks != nil && accepted.egressTasks > 0 {
		m.egressTasks.Add(ctx, int64(accepted.egressTasks), otelmetric.WithAttributes(attrs...))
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

// ehloName is the name the client gave in HELO or EHLO.
func ehloName(conn *ravenserver.Conn) string {
	if conn == nil {
		return ""
	}
	return strings.TrimSpace(conn.Hostname)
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
