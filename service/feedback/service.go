package feedback

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/golang-lru/v2/expirable"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/httpguard"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/feedbackreport"
	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/mailaddr"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

const (
	sourceService                 = "smtp-feedback"
	sourceOneClick                = "one_click_unsubscribe"
	sourceFeedbackSignal          = "feedback_signal"
	signalOneClickUnsubscribe     = "one_click_unsubscribe"
	signalListUnsubscribe         = "list_unsubscribe"
	signalHardBounce              = "hard_bounce"
	signalSpamComplaint           = "spam_complaint"
	signalPolicyViolation         = "policy_violation"
	tenantSuppressionReasonBounce = "bounce"
	tenantSuppressionReasonUnsub  = "unsubscribe"
	globalReasonHardBounce        = "hard_bounce"
	globalReasonSpamComplaint     = "spam_complaint"
	globalReasonPolicyViolation   = "policy_violation"
	instrumentationName           = "github.com/synqronlabs/mxraven/internal/services/smtp-feedback"
)

var eventIDNamespace = uuid.MustParse("9489c9c1-0a34-59bc-a6cb-e2a4a17c65de")

type querier interface {
	ListListenerCredentialsByUsername(context.Context, string) ([]db.ListenerCredential, error)
	InsertFeedbackSignal(context.Context, db.InsertFeedbackSignalParams) (db.FeedbackSignal, error)
	InsertFeedbackLearningEvent(context.Context, db.InsertFeedbackLearningEventParams) (db.FeedbackLearningEvent, error)
	UpdateFeedbackLearningEventStatus(context.Context, db.UpdateFeedbackLearningEventStatusParams) (db.FeedbackLearningEvent, error)
	ApplyTenantSuppressionFromFeedback(context.Context, db.ApplyTenantSuppressionFromFeedbackParams) (db.TenantSuppressionList, error)
	ApplyGlobalSuppressionFromFeedback(context.Context, db.ApplyGlobalSuppressionFromFeedbackParams) (db.GlobalSuppressionList, error)
	CountDistinctFeedbackTenantsForRecipient(context.Context, db.CountDistinctFeedbackTenantsForRecipientParams) (int64, error)
	CountSpamComplaintFeedbackForRecipient(context.Context, db.CountSpamComplaintFeedbackForRecipientParams) (int64, error)
	GetFeedbackDeliveryRefByTokenHash(context.Context, []byte) (db.FeedbackDeliveryRef, error)
	GetTenantReputationState(context.Context, uuid.UUID) (db.TenantReputationState, error)
	InsertTenantReputationEvent(context.Context, db.InsertTenantReputationEventParams) (db.TenantReputationEvent, error)
	ApplyTenantReputationDelta(context.Context, db.ApplyTenantReputationDeltaParams) (db.ApplyTenantReputationDeltaRow, error)
	CountTenantUnsubscribeFeedbackSince(context.Context, db.CountTenantUnsubscribeFeedbackSinceParams) (int64, error)
	GetTenantReputationPolicy(context.Context, uuid.UUID) (db.GetTenantReputationPolicyRow, error)
}

// Options configures the SMTP feedback service: ingestion and learning
// config, logger, database, JetStream, Rspamd learner, and readiness gates.
type Options struct {
	Config          config.SMTPFeedback
	Env             string
	Logger          *slog.Logger
	Queries         querier
	Messaging       *messaging.Client
	HTTPClient      *http.Client
	Learner         *RspamdLearningBridge
	Evidence        learningEvidenceStore
	ReadinessCheck  func(context.Context) error
	ReadinessChecks []probes.Check
}

// Service ingests DSN/ARF feedback and one-click unsubscribes, trains spam
// corpora, and tracks reputation. Use New to construct; ListenAndServe runs
// the HTTP server and consumer.
type Service struct {
	cfg                config.SMTPFeedback
	logger             *slog.Logger
	queries            querier
	messaging          *messaging.Client
	httpClient         *http.Client
	learner            *RspamdLearningBridge
	evidence           learningEvidenceStore
	learningLimiter    *learningLimiter
	reputationPolicies *expirable.LRU[uuid.UUID, reputationPolicy]
	readinessCheck     func(context.Context) error
	readinessChecks    []probes.Check
	signer             *feedbacktoken.Signer
	server             *http.Server
	tracer             trace.Tracer
	metrics            telemetry.OperationMetrics
}

// New builds the SMTP feedback service, resolving config and wiring
// signing, learning, and observability. Missing dependencies return an error.
func New(opts Options) (*Service, error) {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Queries == nil {
		return nil, fmt.Errorf("smtp feedback queries are nil")
	}
	if opts.Messaging == nil {
		return nil, fmt.Errorf("smtp feedback messaging client is nil")
	}
	cfg, err := config.ResolveSMTPFeedbackForEnv(opts.Env, opts.Config)
	if err != nil {
		return nil, err
	}
	signer, err := feedbacktoken.NewSigner(feedbackTokenOptions(cfg.OneClick))
	if err != nil {
		return nil, err
	}
	httpClient := opts.HTTPClient
	if httpClient == nil {
		httpClient = httpguard.NewStatusCallbackClient(time.Duration(cfg.OneClick.ForwardTimeoutSeconds) * time.Second)
	}
	metrics, err := telemetry.NewOperationMetrics(otel.Meter(instrumentationName), "corbie.smtp_feedback")
	if err != nil {
		return nil, fmt.Errorf("smtp feedback metrics: %w", err)
	}
	svc := &Service{
		cfg:                cfg,
		logger:             opts.Logger.With("component", "smtp_feedback"),
		queries:            opts.Queries,
		messaging:          opts.Messaging,
		httpClient:         httpClient,
		learner:            opts.Learner,
		evidence:           opts.Evidence,
		learningLimiter:    newLearningLimiter(cfg.Learning),
		reputationPolicies: expirable.NewLRU[uuid.UUID, reputationPolicy](reputationPolicyCacheSize, nil, reputationPolicyTTL),
		readinessCheck:     opts.ReadinessCheck,
		readinessChecks:    append([]probes.Check(nil), opts.ReadinessChecks...),
		signer:             signer,
		tracer:             otel.Tracer(instrumentationName),
		metrics:            metrics,
	}
	svc.server = &http.Server{
		Addr:         cfg.Addr,
		Handler:      svc.routes(),
		ReadTimeout:  time.Duration(cfg.ReadTimeoutSeconds) * time.Second,
		WriteTimeout: time.Duration(cfg.WriteTimeoutSeconds) * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	return svc, nil
}

// feedbackTokenOptions maps the resolved one-click settings onto the signer's own options: the
// signer owns the token contract and does not read configuration. The key secrets arrived from
// their secret references before the service saw them.
func feedbackTokenOptions(cfg config.SMTPFeedbackOneClick) feedbacktoken.Options {
	keys := make([]feedbacktoken.Key, 0, len(cfg.Signing.Keys))
	for _, key := range cfg.Signing.Keys {
		keys = append(keys, feedbacktoken.Key{KID: key.KID, Secret: key.Secret})
	}
	return feedbacktoken.Options{
		BaseURL:         cfg.BaseURL,
		TokenIssuer:     cfg.TokenIssuer,
		TokenAudience:   cfg.TokenAudience,
		TokenTTLSeconds: cfg.TokenTTLSeconds,
		ActiveKID:       cfg.Signing.ActiveKID,
		Keys:            keys,
	}
}

// ListenAndServe runs the feedback HTTP server and report consumer until
// the context ends, shutting down gracefully on cancellation.
func (s *Service) ListenAndServe(ctx context.Context) error {
	if err := s.messaging.VerifyStream(ctx, s.cfg.StreamName, s.cfg.Subject, s.cfg.RawSubject); err != nil {
		return err
	}
	if err := mailledger.VerifyStream(ctx, s.messaging); err != nil {
		return err
	}
	consumer, err := s.startConsumer(ctx)
	if err != nil {
		return err
	}
	defer consumer.Stop()
	rawConsumer, err := s.startRawConsumer(ctx)
	if err != nil {
		return err
	}
	defer rawConsumer.Stop()
	reputationConsumer, err := s.startReputationConsumer(ctx)
	if err != nil {
		return err
	}
	defer reputationConsumer.Stop()

	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.cfg.Addr)
	if err != nil {
		return fmt.Errorf("smtp feedback: listen %s: %w", s.cfg.Addr, err)
	}
	s.logger.Info("starting smtp feedback service", "addr", s.cfg.Addr, "subject", s.cfg.Subject)
	errCh := make(chan error, 1)
	go func() {
		if err := s.server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
	case err := <-errCh:
		return fmt.Errorf("smtp feedback: serve: %w", err)
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), time.Duration(s.cfg.ShutdownTimeoutSeconds)*time.Second)
	defer cancel()
	if err := s.server.Shutdown(shutCtx); err != nil {
		return fmt.Errorf("smtp feedback: shutdown: %w", err)
	}
	return <-errCh
}

func (s *Service) startConsumer(ctx context.Context) (jetstream.ConsumeContext, error) {
	consumerName := sanitizeConsumerName(s.cfg.ConsumerName)
	consumer, err := s.messaging.StartConsumer(ctx, s.cfg.StreamName, jetstream.ConsumerConfig{
		Name:          consumerName,
		Durable:       consumerName,
		FilterSubject: s.cfg.Subject,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       time.Duration(s.cfg.AckWaitSeconds) * time.Second,
		MaxAckPending: s.cfg.MaxPending,
		MaxDeliver:    10,
	}, 1, s.logger, func(messageCtx context.Context, msg jetstream.Msg) {
		startedAt := time.Now()
		outcome := "invalid"
		defer func() { s.metrics.RecordOperation(messageCtx, "feedback_signal", outcome, time.Since(startedAt)) }()
		logger := telemetry.LoggerWithTrace(s.logger, messageCtx)
		var signal events.FeedbackSignal
		if err := proto.Unmarshal(msg.Data(), &signal); err != nil {
			logger.WarnContext(messageCtx, "smtp feedback signal decode failed", "err", err)
			_ = messaging.Term(messageCtx, logger, msg)
			return
		}
		s.metrics.RecordQueueAge(messageCtx, "feedback_signal", time.UnixMilli(signal.GetOccurredAtUnixMs()), attribute.String("signal_type", signal.GetSignalType().String()))
		if err := s.handleFeedbackSignal(messageCtx, &signal); err != nil {
			outcome = "failed"
			trace.SpanFromContext(messageCtx).RecordError(err)
			logger.WarnContext(messageCtx, "smtp feedback signal processing failed", "signal_id", signal.GetSignalId(), "err", err)
			_ = messaging.Nak(messageCtx, logger, msg)
			return
		}
		outcome = "success"
		_ = messaging.Ack(messageCtx, logger, msg)
	})
	if err != nil {
		return nil, fmt.Errorf("start smtp feedback consumer: %w", err)
	}
	return consumer, nil
}

func (s *Service) startRawConsumer(ctx context.Context) (jetstream.ConsumeContext, error) {
	consumerName := sanitizeConsumerName(s.cfg.RawConsumerName)
	consumer, err := s.messaging.StartConsumer(ctx, s.cfg.StreamName, jetstream.ConsumerConfig{
		Name:          consumerName,
		Durable:       consumerName,
		FilterSubject: s.cfg.RawSubject,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       time.Duration(s.cfg.AckWaitSeconds) * time.Second,
		MaxAckPending: s.cfg.MaxPending,
		MaxDeliver:    10,
	}, 1, s.logger, func(messageCtx context.Context, msg jetstream.Msg) {
		startedAt := time.Now()
		outcome := "invalid"
		defer func() { s.metrics.RecordOperation(messageCtx, "raw_report", outcome, time.Since(startedAt)) }()
		logger := telemetry.LoggerWithTrace(s.logger, messageCtx)
		var report events.RawFeedbackReport
		if err := proto.Unmarshal(msg.Data(), &report); err != nil {
			logger.WarnContext(messageCtx, "smtp raw feedback decode failed", "err", err)
			_ = messaging.Term(messageCtx, logger, msg)
			return
		}
		s.metrics.RecordQueueAge(messageCtx, "raw_report", time.UnixMilli(report.GetReceivedAtUnixMs()))
		if err := s.handleRawFeedbackReport(messageCtx, &report); err != nil {
			outcome = "failed"
			trace.SpanFromContext(messageCtx).RecordError(err)
			logger.WarnContext(messageCtx, "smtp raw feedback processing failed", "report_id", report.GetReportId(), "err", err)
			_ = messaging.Nak(messageCtx, logger, msg)
			return
		}
		outcome = "success"
		_ = messaging.Ack(messageCtx, logger, msg)
	})
	if err != nil {
		return nil, fmt.Errorf("start smtp raw feedback consumer: %w", err)
	}
	return consumer, nil
}

func (s *Service) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", probes.HealthHandler())
	mux.HandleFunc("GET /readyz", s.handleReady)
	mux.Handle("POST /v1/feedback/learn/spam", otelhttp.NewHandler(http.HandlerFunc(s.handleLearnSpam), "POST /v1/feedback/learn/spam"))
	mux.Handle("POST /v1/feedback/learn/ham", otelhttp.NewHandler(http.HandlerFunc(s.handleLearnHam), "POST /v1/feedback/learn/ham"))
	mux.HandleFunc("POST /v1/feedback/learn/{disposition}", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusBadRequest, "learning disposition must be spam or ham")
	})
	mux.HandleFunc("/v1/feedback/learn/{disposition}", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	})
	mux.Handle("POST /v1/feedback/unsubscribe/{token}", otelhttp.NewHandler(http.HandlerFunc(s.handleOneClickUnsubscribe), "POST /v1/feedback/unsubscribe/{token}"))
	mux.HandleFunc("/v1/feedback/unsubscribe/{token}", func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	})
	return mux
}

func (s *Service) handleReady(w http.ResponseWriter, r *http.Request) {
	checks := append([]probes.Check(nil), s.readinessChecks...)
	if s.readinessCheck != nil {
		checks = append(checks, probes.Named("dependencies", s.readinessCheck))
	}
	probes.ReadinessHandler(probes.Options{Logger: s.logger, Checks: checks}).ServeHTTP(w, r)
}

func (s *Service) handleOneClickUnsubscribe(w http.ResponseWriter, r *http.Request) {
	ctx := ctxWithRequest(r)
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	if err := validateOneClickBody(r); err != nil {
		writeError(w, http.StatusBadRequest, "invalid one-click unsubscribe request")
		return
	}
	claims, err := s.signer.Verify(r.PathValue("token"))
	if err != nil {
		writeError(w, http.StatusUnauthorized, "invalid token")
		return
	}
	now := time.Now().UTC()
	signalID, err := uuid.Parse(strings.TrimSpace(claims.ID))
	if err != nil {
		signalID = deterministicUUID("one-click", claims.TenantID, claims.Recipient, claims.ID)
	}
	tenantID, err := uuid.Parse(strings.TrimSpace(claims.TenantID))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid token")
		return
	}
	row, err := s.insertSignal(ctx, signalInput{
		SignalID:   signalID,
		OccurredAt: now,
		SignalType: signalOneClickUnsubscribe,
		Source:     sourceOneClick,
		TenantID:   tenantID,
		ListenerID: parseOptionalUUID(claims.ListenerID),
		Recipient:  claims.Recipient,
		MessageRef: claims.MessageRef,
		TaskID:     parseOptionalUUID(claims.TaskID),
		StreamType: claims.StreamType,
	})
	if err != nil {
		logger.WarnContext(ctx, "one-click feedback insert failed", "err", err)
		writeError(w, http.StatusInternalServerError, "unable to process unsubscribe")
		return
	}
	if err := s.applyReputationForFeedback(ctx, row); err != nil {
		logger.WarnContext(ctx, "one-click reputation update failed", "signal_id", row.SignalID, "err", err)
		writeError(w, http.StatusInternalServerError, "unable to process unsubscribe")
		return
	}
	suppression, err := s.applyTenantSuppression(ctx, tenantID, row.NormalizedRecipient, tenantSuppressionReasonUnsub, sourceOneClick, row.SignalID, row.OccurredAt)
	if err != nil {
		logger.WarnContext(ctx, "one-click suppression failed", "err", err)
		writeError(w, http.StatusInternalServerError, "unable to process unsubscribe")
		return
	}
	s.publishFeedbackLedger(ctx, row, events.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_ONE_CLICK_UNSUBSCRIBE_RECEIVED)
	s.publishSuppressionLedger(ctx, tenantID, row.ListenerID, row, "tenant", tenantSuppressionReasonUnsub, uint64(suppression.FeedbackCount)) // #nosec G115 -- feedback count is a non-negative DB count
	s.forwardTenantOneClick(ctx, claims.TenantURLs)
	writeJSON(w, http.StatusOK, `{"status":"unsubscribed"}`)
}

func validateOneClickBody(r *http.Request) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, 1025))
	if err != nil {
		return err
	}
	if len(body) > 1024 {
		return fmt.Errorf("one-click request body too large")
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	if len(bytes.TrimSpace(body)) == 0 {
		return fmt.Errorf("empty one-click request body")
	}
	values, err := url.ParseQuery(string(body))
	if err != nil {
		return err
	}
	if values.Get("List-Unsubscribe") != "One-Click" {
		return fmt.Errorf("missing one-click form value")
	}
	return nil
}

func (s *Service) forwardTenantOneClick(ctx context.Context, urls []string) {
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	for _, target := range urls {
		target = strings.TrimSpace(target)
		if target == "" {
			continue
		}
		normalized, err := httpguard.ValidateStatusCallbackURL(target)
		if err != nil {
			logger.DebugContext(ctx, "tenant one-click forward URL rejected", "err", err)
			continue
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, normalized, strings.NewReader("List-Unsubscribe=One-Click"))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		resp, err := s.httpClient.Do(req)
		if err != nil {
			logger.DebugContext(ctx, "tenant one-click forward failed", "err", err)
			continue
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}
}

func (s *Service) handleFeedbackSignal(ctx context.Context, msg *events.FeedbackSignal) error {
	input, eventType, err := signalInputFromProto(msg)
	if err != nil {
		return err
	}
	row, err := s.insertSignal(ctx, input)
	if err != nil {
		return err
	}
	s.publishFeedbackLedger(ctx, row, eventType)
	if err := s.applyReputationForFeedback(ctx, row); err != nil {
		return err
	}

	switch input.SignalType {
	case signalHardBounce:
		suppression, err := s.applyTenantSuppression(ctx, input.TenantID, row.NormalizedRecipient, tenantSuppressionReasonBounce, input.Source, row.SignalID, row.OccurredAt)
		if err != nil {
			return err
		}
		s.publishSuppressionLedger(ctx, input.TenantID, row.ListenerID, row, "tenant", tenantSuppressionReasonBounce, uint64(suppression.FeedbackCount)) // #nosec G115 -- feedback count is a non-negative DB count
		return s.maybePromoteGlobal(ctx, row, globalReasonHardBounce)
	case signalPolicyViolation:
		suppression, err := s.applyTenantSuppression(ctx, input.TenantID, row.NormalizedRecipient, tenantSuppressionReasonBounce, input.Source, row.SignalID, row.OccurredAt)
		if err != nil {
			return err
		}
		s.publishSuppressionLedger(ctx, input.TenantID, row.ListenerID, row, "tenant", tenantSuppressionReasonBounce, uint64(suppression.FeedbackCount)) // #nosec G115 -- feedback count is a non-negative DB count
		return s.maybePromoteGlobal(ctx, row, globalReasonPolicyViolation)
	case signalSpamComplaint:
		global, err := s.applyGlobalSuppression(ctx, row.NormalizedRecipient, globalReasonSpamComplaint, input.Source, row.SignalID, row.OccurredAt, 1)
		if err != nil {
			return err
		}
		s.publishSuppressionLedger(ctx, input.TenantID, row.ListenerID, row, "global", globalReasonSpamComplaint, uint64(global.FeedbackCount)) // #nosec G115 -- feedback count is a non-negative DB count
		return nil
	case signalListUnsubscribe:
		suppression, err := s.applyTenantSuppression(ctx, input.TenantID, row.NormalizedRecipient, tenantSuppressionReasonUnsub, input.Source, row.SignalID, row.OccurredAt)
		if err != nil {
			return err
		}
		s.publishSuppressionLedger(ctx, input.TenantID, row.ListenerID, row, "tenant", tenantSuppressionReasonUnsub, uint64(suppression.FeedbackCount)) // #nosec G115 -- feedback count is a non-negative DB count
		return nil
	default:
		return nil
	}
}

func (s *Service) handleRawFeedbackReport(ctx context.Context, report *events.RawFeedbackReport) error {
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	if report == nil {
		return fmt.Errorf("raw feedback report is nil")
	}
	if maxBytes := s.cfg.MaxReportBytes; maxBytes > 0 && int64(len(report.GetRawRfc822())) > maxBytes {
		logger.WarnContext(ctx, "smtp raw feedback report exceeds configured max", "report_id", report.GetReportId(), "size_bytes", len(report.GetRawRfc822()), "max_bytes", maxBytes)
		return nil
	}
	parsed, err := feedbackreport.Parse(report.GetRawRfc822())
	if err != nil {
		logger.WarnContext(ctx, "smtp raw feedback parse failed", "report_id", report.GetReportId(), "err", err)
		return nil
	}
	tokens := make([]string, 0, len(report.GetRcptTo())+len(parsed.Tokens))
	for _, rcpt := range report.GetRcptTo() {
		if token := feedbacktoken.DeliveryTokenFromAddress(rcpt); token != "" {
			tokens = append(tokens, token)
		}
	}
	tokens = append(tokens, parsed.Tokens...)
	tokens = uniqueStrings(tokens)
	if parsed.Signal == nil || len(tokens) == 0 {
		logger.DebugContext(ctx, "smtp raw feedback report is not actionable", "report_id", report.GetReportId(), "token_count", len(tokens))
		return nil
	}
	ref, token, ok, err := s.lookupDeliveryRef(ctx, tokens)
	if err != nil {
		return err
	}
	if !ok {
		logger.DebugContext(ctx, "smtp raw feedback report is uncorrelated", "report_id", report.GetReportId())
		return nil
	}
	signal := &events.FeedbackSignal{
		SignalId:           deterministicUUID("raw-feedback", report.GetReportId(), token, parsed.Signal.Type.String()).String(),
		OccurredAtUnixMs:   report.GetReceivedAtUnixMs(),
		SignalType:         parsed.Signal.Type,
		Source:             parsed.Signal.Source,
		TenantId:           ref.TenantID.String(),
		ListenerId:         listenerIDString(ref.ListenerID),
		Recipient:          ref.Recipient,
		MessageRef:         valueString(ref.MessageRef),
		TaskId:             uuidString(ref.TaskID),
		StreamType:         valueString(ref.StreamType),
		SmtpStatusCode:     parsed.Signal.SMTPStatusCode,
		EnhancedStatusCode: parsed.Signal.EnhancedStatusCode,
		DiagnosticText:     parsed.Signal.DiagnosticText,
	}
	return s.handleFeedbackSignal(ctx, signal)
}

func (s *Service) lookupDeliveryRef(ctx context.Context, tokens []string) (db.FeedbackDeliveryRef, string, bool, error) {
	for _, token := range tokens {
		if err := s.signer.VerifyDeliveryToken(token); err != nil {
			continue
		}
		ref, err := s.queries.GetFeedbackDeliveryRefByTokenHash(ctx, feedbacktoken.DeliveryTokenHash(token))
		if err == nil {
			return ref, token, true, nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		return db.FeedbackDeliveryRef{}, "", false, err
	}
	return db.FeedbackDeliveryRef{}, "", false, nil
}

type signalInput struct {
	SignalID           uuid.UUID
	OccurredAt         time.Time
	SignalType         string
	Source             string
	TenantID           uuid.UUID
	ListenerID         uuid.UUID
	Recipient          string
	MessageRef         string
	TaskID             uuid.UUID
	StreamType         string
	SMTPStatusCode     int32
	EnhancedStatusCode string
	DiagnosticText     string
}

func signalInputFromProto(msg *events.FeedbackSignal) (signalInput, events.MailEventType, error) {
	if msg == nil {
		return signalInput{}, events.MailEventType_MAIL_EVENT_TYPE_UNSPECIFIED, fmt.Errorf("feedback signal is nil")
	}
	signalID, err := uuid.Parse(strings.TrimSpace(msg.GetSignalId()))
	if err != nil {
		return signalInput{}, events.MailEventType_MAIL_EVENT_TYPE_UNSPECIFIED, fmt.Errorf("feedback signal_id must be a UUID: %w", err)
	}
	tenantID, err := uuid.Parse(strings.TrimSpace(msg.GetTenantId()))
	if err != nil {
		return signalInput{}, events.MailEventType_MAIL_EVENT_TYPE_UNSPECIFIED, fmt.Errorf("feedback tenant_id must be a UUID: %w", err)
	}
	occurredAt := time.UnixMilli(msg.GetOccurredAtUnixMs()).UTC()
	if msg.GetOccurredAtUnixMs() <= 0 {
		occurredAt = time.Now().UTC()
	}
	signalType, eventType, err := mapSignalType(msg.GetSignalType())
	if err != nil {
		return signalInput{}, events.MailEventType_MAIL_EVENT_TYPE_UNSPECIFIED, err
	}
	source := strings.TrimSpace(msg.GetSource())
	if source == "" {
		source = sourceFeedbackSignal
	}
	streamType := strings.ToLower(strings.TrimSpace(msg.GetStreamType()))
	if ledgerStreamType(&streamType) == events.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED {
		return signalInput{}, events.MailEventType_MAIL_EVENT_TYPE_UNSPECIFIED, fmt.Errorf("feedback stream_type must be transactional, marketing, or system")
	}
	smtpStatusCode := msg.GetSmtpStatusCode()
	if smtpStatusCode > math.MaxInt32 {
		return signalInput{}, events.MailEventType_MAIL_EVENT_TYPE_UNSPECIFIED, fmt.Errorf("feedback smtp_status_code %d is out of range", smtpStatusCode)
	}
	return signalInput{
		SignalID:           signalID,
		OccurredAt:         occurredAt,
		SignalType:         signalType,
		Source:             source,
		TenantID:           tenantID,
		ListenerID:         parseOptionalUUID(msg.GetListenerId()),
		Recipient:          msg.GetRecipient(),
		MessageRef:         msg.GetMessageRef(),
		TaskID:             parseOptionalUUID(msg.GetTaskId()),
		StreamType:         streamType,
		SMTPStatusCode:     int32(smtpStatusCode),
		EnhancedStatusCode: msg.GetEnhancedStatusCode(),
		DiagnosticText:     msg.GetDiagnosticText(),
	}, eventType, nil
}

func mapSignalType(signalType events.FeedbackSignalType) (string, events.MailEventType, error) {
	switch signalType {
	case events.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_HARD_BOUNCE:
		return signalHardBounce, events.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED, nil
	case events.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_SPAM_COMPLAINT:
		return signalSpamComplaint, events.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_ARF_RECEIVED, nil
	case events.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_POLICY_VIOLATION:
		return signalPolicyViolation, events.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_DSN_RECEIVED, nil
	case events.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_LIST_UNSUBSCRIBE:
		return signalListUnsubscribe, events.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_ONE_CLICK_UNSUBSCRIBE_RECEIVED, nil
	default:
		return "", events.MailEventType_MAIL_EVENT_TYPE_UNSPECIFIED, fmt.Errorf("feedback signal_type must be specified")
	}
}

func (s *Service) insertSignal(ctx context.Context, input signalInput) (db.FeedbackSignal, error) {
	recipient := strings.TrimSpace(input.Recipient)
	normalizedRecipient := normalizeMailbox(recipient)
	if normalizedRecipient == "" {
		return db.FeedbackSignal{}, fmt.Errorf("feedback recipient must not be empty")
	}
	return s.queries.InsertFeedbackSignal(ctx, db.InsertFeedbackSignalParams{
		SignalID:            input.SignalID,
		TenantID:            input.TenantID,
		Recipient:           recipient,
		NormalizedRecipient: normalizedRecipient,
		SignalType:          input.SignalType,
		Source:              input.Source,
		OccurredAt:          input.OccurredAt,
		ListenerID:          pgUUID(input.ListenerID),
		MessageRef:          optionalString(input.MessageRef),
		TaskID:              pgUUID(input.TaskID),
		StreamType:          optionalString(input.StreamType),
		SmtpStatusCode:      optionalInt32(input.SMTPStatusCode),
		EnhancedStatusCode:  optionalString(input.EnhancedStatusCode),
		DiagnosticText:      optionalString(input.DiagnosticText),
	})
}

func (s *Service) applyTenantSuppression(ctx context.Context, tenantID uuid.UUID, recipient, reason, source string, sourceEventID uuid.UUID, occurredAt time.Time) (db.TenantSuppressionList, error) {
	canonical, err := suppressionCanonical(recipient)
	if err != nil {
		return db.TenantSuppressionList{}, err
	}
	return s.queries.ApplyTenantSuppressionFromFeedback(ctx, db.ApplyTenantSuppressionFromFeedbackParams{
		TenantID:              tenantID,
		EmailAddress:          recipient,
		CanonicalEmailAddress: canonical,
		Reason:                optionalString(reason),
		Source:                optionalString(source),
		SourceEventID:         pgUUID(sourceEventID),
		LastFeedbackAt:        pgTime(occurredAt),
	})
}

func (s *Service) applyGlobalSuppression(ctx context.Context, recipient, reason, source string, sourceEventID uuid.UUID, occurredAt time.Time, count int64) (db.GlobalSuppressionList, error) {
	if count <= 0 {
		count = 1
	}
	canonical, err := suppressionCanonical(recipient)
	if err != nil {
		return db.GlobalSuppressionList{}, err
	}
	return s.queries.ApplyGlobalSuppressionFromFeedback(ctx, db.ApplyGlobalSuppressionFromFeedbackParams{
		EmailAddress:          recipient,
		CanonicalEmailAddress: canonical,
		Reason:                optionalString(reason),
		Source:                optionalString(source),
		SourceEventID:         pgUUID(sourceEventID),
		FeedbackCount:         count,
		LastFeedbackAt:        pgTime(occurredAt),
	})
}

// suppressionCanonical computes the provider-canonical mailbox used to merge
// provider-equivalent feedback into one suppression.
func suppressionCanonical(recipient string) (string, error) {
	canonical, err := mailaddr.CanonicalAddress(recipient)
	if err != nil {
		return "", fmt.Errorf("canonicalize suppression recipient %q: %w", recipient, err)
	}
	return canonical, nil
}

func (s *Service) maybePromoteGlobal(ctx context.Context, row db.FeedbackSignal, fallbackReason string) error {
	since := time.Now().UTC().AddDate(0, 0, -s.cfg.GlobalSuppression.WindowDays)
	count, err := s.queries.CountDistinctFeedbackTenantsForRecipient(ctx, db.CountDistinctFeedbackTenantsForRecipientParams{
		NormalizedRecipient: row.NormalizedRecipient,
		OccurredAt:          since,
	})
	if err != nil {
		return err
	}
	if count < int64(s.cfg.GlobalSuppression.DistinctTenantThreshold) {
		return nil
	}
	reason := fallbackReason
	complaintCount, err := s.queries.CountSpamComplaintFeedbackForRecipient(ctx, db.CountSpamComplaintFeedbackForRecipientParams{
		NormalizedRecipient: row.NormalizedRecipient,
		OccurredAt:          since,
	})
	if err != nil {
		return err
	}
	if complaintCount > 0 {
		reason = globalReasonSpamComplaint
	}
	global, err := s.applyGlobalSuppression(ctx, row.NormalizedRecipient, reason, row.Source, row.SignalID, row.OccurredAt, count)
	if err != nil {
		return err
	}
	s.publishSuppressionLedger(ctx, row.TenantID, row.ListenerID, row, "global", reason, uint64(global.FeedbackCount)) // #nosec G115 -- feedback count is a non-negative DB count
	return nil
}

func (s *Service) publishFeedbackLedger(ctx context.Context, row db.FeedbackSignal, eventType events.MailEventType) {
	event := s.baseLedgerEvent(row, eventType)
	event.FeedbackSignalType = row.SignalType
	s.publishLedger(ctx, event)
}

func (s *Service) publishSuppressionLedger(ctx context.Context, tenantID uuid.UUID, listenerID pgtype.UUID, row db.FeedbackSignal, scope, reason string, count uint64) {
	event := s.baseLedgerEvent(row, events.MailEventType_MAIL_EVENT_TYPE_SUPPRESSION_APPLIED)
	event.TenantId = tenantID.String()
	if listenerID.Valid {
		event.ListenerId = uuid.UUID(listenerID.Bytes).String()
	}
	event.FeedbackSignalType = row.SignalType
	event.SuppressionScope = scope
	event.SuppressionReason = reason
	event.SuppressionFeedbackCount = count
	s.publishLedger(ctx, event)
}

func (s *Service) baseLedgerEvent(row db.FeedbackSignal, eventType events.MailEventType) *events.MailEvent {
	eventID := deterministicUUID("ledger", eventType.String(), row.SignalID.String())
	return &events.MailEvent{
		EventId:            eventID.String(),
		OccurredAtUnixMs:   row.OccurredAt.UTC().UnixMilli(),
		SchemaVersion:      mailledger.SchemaVersion,
		EventType:          eventType,
		SourceService:      sourceService,
		TenantId:           row.TenantID.String(),
		ListenerId:         listenerIDString(row.ListenerID),
		Direction:          events.MailDirection_MAIL_DIRECTION_OUTBOUND,
		StreamType:         ledgerStreamType(row.StreamType),
		MessageRef:         valueString(row.MessageRef),
		TaskId:             uuidString(row.TaskID),
		RecipientDomain:    recipientDomain(row.NormalizedRecipient),
		DeliveryChannel:    events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		FeedbackSignalType: row.SignalType,
	}
}

func (s *Service) publishLedger(ctx context.Context, event *events.MailEvent) {
	if s == nil || s.messaging == nil || event == nil {
		return
	}
	if err := s.messaging.Publish(ctx, config.DefaultLedgerWriterSubject, event, messaging.WithMessageID(event.GetEventId())); err != nil {
		telemetry.LoggerWithTrace(s.logger, ctx).WarnContext(ctx, "smtp feedback mail ledger publish failed", "event_id", event.GetEventId(), "event_type", event.GetEventType().String(), "err", err)
	}
}

func sanitizeConsumerName(value string) string {
	replacer := strings.NewReplacer(":", "-", ".", "-", "_", "-")
	return replacer.Replace(value)
}

func deterministicUUID(parts ...string) uuid.UUID {
	hash := sha256.New()
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		_, _ = fmt.Fprintf(hash, "%d:", len(trimmed))
		_, _ = hash.Write([]byte(trimmed))
		_, _ = hash.Write([]byte{0})
	}
	return uuid.NewSHA1(eventIDNamespace, hash.Sum(nil))
}

func parseOptionalUUID(raw string) uuid.UUID {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return uuid.Nil
	}
	parsed, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil
	}
	return parsed
}

func pgUUID(value uuid.UUID) pgtype.UUID {
	if value == uuid.Nil {
		return pgtype.UUID{}
	}
	return pgtype.UUID{Bytes: value, Valid: true}
}

func pgTime(value time.Time) pgtype.Timestamptz {
	if value.IsZero() {
		value = time.Now().UTC()
	}
	return pgtype.Timestamptz{Time: value.UTC(), Valid: true}
}

func optionalString(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}

func optionalInt32(value int32) *int32 {
	if value == 0 {
		return nil
	}
	return &value
}

func normalizeMailbox(value string) string {
	normalized, err := mailaddr.NormalizeMailbox(value)
	if err != nil {
		return ""
	}
	return normalized
}

func listenerIDString(value pgtype.UUID) string {
	if !value.Valid {
		return ""
	}
	return uuid.UUID(value.Bytes).String()
}

func uuidString(value pgtype.UUID) string {
	if !value.Valid {
		return ""
	}
	return uuid.UUID(value.Bytes).String()
}

func valueString(value *string) string {
	if value == nil {
		return ""
	}
	return strings.TrimSpace(*value)
}

func uniqueStrings(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func ledgerStreamType(value *string) events.MailStreamType {
	streamType := ""
	if value != nil {
		streamType = *value
	}
	switch strings.ToLower(strings.TrimSpace(streamType)) {
	case "transactional":
		return events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL
	case "marketing":
		return events.MailStreamType_MAIL_STREAM_TYPE_MARKETING
	case "system":
		return events.MailStreamType_MAIL_STREAM_TYPE_SYSTEM
	default:
		return events.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED
	}
}

func recipientDomain(address string) string {
	at := strings.LastIndex(address, "@")
	if at < 0 || at == len(address)-1 {
		return ""
	}
	return strings.Trim(strings.TrimSpace(address[at+1:]), ".")
}

func ctxWithRequest(r *http.Request) context.Context {
	if r == nil {
		return context.Background()
	}
	return r.Context()
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, fmt.Sprintf(`{"error":%q}`, message))
}

// writeErrorWithTraceID writes one JSON error body that also carries the request
// trace id. Evidence misses are answered without an error reaching a higher
// layer, so the trace id is how a client response is correlated with the
// server-side lookup.
func writeErrorWithTraceID(w http.ResponseWriter, r *http.Request, status int, message string) {
	spanContext := trace.SpanContext{}
	if r != nil {
		spanContext = trace.SpanFromContext(r.Context()).SpanContext()
	}
	if !spanContext.IsValid() {
		writeError(w, status, message)
		return
	}
	writeJSON(w, status, fmt.Sprintf(`{"error":%q,"trace_id":%q}`, message, spanContext.TraceID().String()))
}
