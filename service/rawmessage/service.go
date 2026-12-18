// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package rawmessage

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"uuid"

	"github.com/golang-jwt/jwt/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/config"
	rawmessage "corbie.sh/rawtoken"
	"corbie.sh/store/objectkey"
	"corbie.sh/store/spool"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

const instrumentationName = "corbie.sh/service/rawmessage"

const maxBearerTokenBytes = 16 * 1024

// Options configures the raw-message HTTP service: resolved config,
// environment, logger, the spool it reads messages from, and readiness gate.
type Options struct {
	Config         config.RawMessageHTTP
	Env            string
	Logger         *slog.Logger
	Messages       MessageStore
	ReadinessCheck func(context.Context) error
}

// MessageStore describes and reads stored messages. *spool.Spool implements it.
type MessageStore interface {
	Stat(ctx context.Context, key string) (spool.Object, error)
	Get(ctx context.Context, key string, w io.Writer) (spool.Object, error)
}

// Service serves stored raw messages over HTTP with bearer-token auth, each
// token confined to one message of its own workspace. Use New to construct;
// ListenAndServe runs it.
type Service struct {
	cfg            config.RawMessageHTTP
	logger         *slog.Logger
	server         *http.Server
	addr           string
	messages       MessageStore
	readinessCheck func(context.Context) error
	metrics        rawMessageMetrics
	tracer         trace.Tracer
}

// New builds the raw-message service, resolving config and binding routes.
// Missing dependencies return an error.
func New(opts Options) (*Service, error) {
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger = logger.With("component", "raw_message")

	if opts.Messages == nil {
		return nil, fmt.Errorf("raw message store is nil")
	}
	cfg, err := config.ResolveRawMessageHTTPForEnv(opts.Env, opts.Config)
	if err != nil {
		return nil, err
	}
	metrics, err := newRawMessageMetrics(otel.Meter(instrumentationName))
	if err != nil {
		return nil, fmt.Errorf("raw message metrics: %w", err)
	}

	s := &Service{
		cfg:            cfg,
		logger:         logger,
		addr:           cfg.Addr,
		messages:       opts.Messages,
		readinessCheck: opts.ReadinessCheck,
		metrics:        metrics,
		tracer:         otel.Tracer(instrumentationName),
	}
	s.server = &http.Server{
		Addr:         cfg.Addr,
		Handler:      s.routes(),
		ReadTimeout:  time.Duration(cfg.ReadTimeoutSeconds) * time.Second,
		WriteTimeout: time.Duration(cfg.WriteTimeoutSeconds) * time.Second,
		IdleTimeout:  60 * time.Second,
	}
	return s, nil
}

// ListenAndServe serves raw messages until the context ends or the listener
// fails. It shuts down gracefully on context cancellation.
func (s *Service) ListenAndServe(ctx context.Context) error {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("raw message: listen %s: %w", s.addr, err)
	}
	s.logger.Info("starting raw message service", "addr", s.addr)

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
		return fmt.Errorf("raw message: serve: %w", err)
	}

	shutCtx, cancel := context.WithTimeout(context.Background(), time.Duration(s.cfg.ShutdownTimeoutSeconds)*time.Second)
	defer cancel()
	if err := s.server.Shutdown(shutCtx); err != nil {
		return fmt.Errorf("raw message: shutdown: %w", err)
	}
	return <-errCh
}

func (s *Service) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /readyz", s.readyz)
	mux.HandleFunc("GET /messages/{name}", s.serveMessage)
	mux.HandleFunc("/messages/{name}", methodNotAllowed)
	return mux
}

func (s *Service) healthz(w http.ResponseWriter, r *http.Request) {
	probes.HealthHandler().ServeHTTP(w, r)
}

func (s *Service) readyz(w http.ResponseWriter, r *http.Request) {
	checks := make([]probes.Check, 0, 1)
	if s.readinessCheck != nil {
		checks = append(checks, probes.Named("spool_root", s.readinessCheck))
	}
	probes.ReadinessHandler(probes.Options{Logger: s.logger, Checks: checks}).ServeHTTP(w, r)
}

func methodNotAllowed(w http.ResponseWriter, _ *http.Request) {
	writeError(w, http.StatusMethodNotAllowed, "method not allowed")
}

func (s *Service) serveMessage(w http.ResponseWriter, r *http.Request) {
	ctx, span := s.tracer.Start(r.Context(), "raw_message.serve")
	defer span.End()
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	rec := &requestRecord{status: http.StatusOK, outcome: "delivered", startedAt: time.Now()}
	defer s.finish(ctx, logger, r, rec)

	name := r.PathValue("name")
	requestTaskID, ok := strings.CutSuffix(name, ".eml")
	if !ok || strings.TrimSpace(requestTaskID) == "" {
		rec.refuse(w, http.StatusNotFound, "bad_path", nil)
		return
	}
	rec.taskID = requestTaskID

	claims, err := s.verifyRequestToken(r)
	if err != nil {
		s.metrics.recordTokenFailure(ctx, tokenFailureReason(err))
		rec.refuse(w, http.StatusUnauthorized, "auth_failed", err)
		return
	}
	rec.taskID, rec.tenantID, rec.listenerID = claims.TaskID, claims.TenantID, claims.ListenerID

	if err := authorizeClaimsForRequest(claims, requestTaskID); err != nil {
		rec.refuse(w, http.StatusForbidden, "forbidden", err)
		return
	}
	if err := authorizeSpoolKey(claims); err != nil {
		rec.refuse(w, http.StatusForbidden, "unsafe_spool_key", err)
		return
	}
	object, err := s.describe(ctx, claims)
	if err != nil {
		status, outcome := fileErrorStatus(err)
		rec.refuse(w, status, outcome, err)
		return
	}
	rec.bytes = object.Size
	rec.status, rec.outcome, rec.cause = s.stream(ctx, logger, w, r, claims, object)
}

// requestRecord is what one request's completion log and metrics report. Its fields name the
// message, never its content; cause is the error behind a refusal, logged for the operator and
// never sent to the client.
type requestRecord struct {
	status     int
	outcome    string
	taskID     string
	tenantID   string
	listenerID string
	bytes      int64
	cause      error
	startedAt  time.Time
}

// refuse answers the request with status and a generic message, and records why.
func (rec *requestRecord) refuse(w http.ResponseWriter, status int, outcome string, cause error) {
	rec.status, rec.outcome, rec.cause = status, outcome, cause
	writeError(w, status, errorMessageForStatus(status))
}

// finish records the request's metrics and logs its completion. A storage failure (5xx) is an
// error and an integrity mismatch a warning, both with their cause; refused credentials and
// missing messages are expected and logged at info.
func (s *Service) finish(ctx context.Context, logger *slog.Logger, r *http.Request, rec *requestRecord) {
	s.metrics.recordRequest(ctx, rec.outcome, rec.status)
	level := slog.LevelInfo
	switch {
	case rec.status >= http.StatusInternalServerError:
		level = slog.LevelError
	case rec.status == http.StatusConflict:
		level = slog.LevelWarn
	}
	attrs := []any{
		"task_id", rec.taskID,
		"tenant_id", rec.tenantID,
		"listener_id", rec.listenerID,
		"status", rec.status,
		"outcome", rec.outcome,
		"remote_ip_hash", telemetry.HashLogValue(telemetry.HostFromAddr(r.RemoteAddr)),
		"bytes", rec.bytes,
		"duration_ms", time.Since(rec.startedAt).Milliseconds(),
	}
	if rec.cause != nil {
		attrs = append(attrs, "err", rec.cause)
	}
	logger.Log(ctx, level, "raw message request completed", attrs...)
}

// stream sends the described message. The stored object's digest is known to be right only after
// its last byte is read, so a message that turns out corrupt, or a read that fails, once bytes are
// sent aborts the connection: the client sees a truncated response, never a clean one. A read that
// fails before any byte is sent is answered 503, and its cause returned for the completion log.
func (s *Service) stream(ctx context.Context, logger *slog.Logger, w http.ResponseWriter, r *http.Request, claims *rawmessage.Claims, object spool.Object) (int, string, error) {
	w.Header().Set("Content-Type", "message/rfc822")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", claims.TaskID+".eml"))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Length", strconv.FormatInt(object.Size, 10))
	s.metrics.recordBytes(ctx, object.Size)
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return http.StatusOK, "delivered", nil
	}
	body := &countingWriter{w: w}
	if _, err := s.messages.Get(ctx, claims.SpoolKey, body); err != nil {
		if body.n == 0 {
			w.Header().Del("Content-Length")
			w.Header().Del("Content-Disposition")
			writeError(w, http.StatusServiceUnavailable, errorMessageForStatus(http.StatusServiceUnavailable))
			return http.StatusServiceUnavailable, "spool_unavailable", fmt.Errorf("%w: read: %w", errSpoolUnavailable, err)
		}
		logger.ErrorContext(ctx, "raw message stream aborted", "task_id", claims.TaskID,
			"tenant_id", claims.TenantID, "listener_id", claims.ListenerID, "sent", body.n, "err", err)
		panic(http.ErrAbortHandler)
	}
	return http.StatusOK, "delivered", nil
}

// countingWriter counts the bytes written through it. It forwards no empty write, which would
// commit the response's status before any byte is known to be sent.
type countingWriter struct {
	w io.Writer
	n int64
}

func (c *countingWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

func (s *Service) verifyRequestToken(r *http.Request) (*rawmessage.Claims, error) {
	tokenString, err := bearerToken(r.Header.Get("Authorization"))
	if err != nil {
		return nil, err
	}
	claims := &rawmessage.Claims{}
	token, err := jwt.ParseWithClaims(tokenString, claims, func(token *jwt.Token) (any, error) {
		if token.Method != jwt.SigningMethodHS256 {
			return nil, fmt.Errorf("unexpected raw message token alg %q", token.Method.Alg())
		}
		kid, _ := token.Header["kid"].(string)
		return rawmessage.SigningKeyByKID(s.cfg.Signing, kid)
	}, jwt.WithIssuer(s.cfg.TokenIssuer), jwt.WithAudience(s.cfg.TokenAudience), jwt.WithExpirationRequired(), jwt.WithIssuedAt())
	if err != nil {
		return nil, err
	}
	if !token.Valid {
		return nil, fmt.Errorf("raw message token is invalid")
	}
	return claims, nil
}

func bearerToken(header string) (string, error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return "", fmt.Errorf("missing bearer token")
	}
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || strings.TrimSpace(token) == "" {
		return "", fmt.Errorf("malformed bearer token")
	}
	token = strings.TrimSpace(token)
	if len(token) > maxBearerTokenBytes {
		return "", fmt.Errorf("bearer token is too large")
	}
	return token, nil
}

func authorizeClaimsForRequest(claims *rawmessage.Claims, requestTaskID string) error {
	if claims == nil {
		return fmt.Errorf("raw message claims are nil")
	}
	if strings.TrimSpace(claims.TaskID) == "" || strings.TrimSpace(claims.Subject) == "" {
		return fmt.Errorf("raw message token missing task id")
	}
	if claims.TaskID != requestTaskID || claims.Subject != requestTaskID {
		return fmt.Errorf("raw message token task id mismatch")
	}
	if strings.TrimSpace(claims.TenantID) == "" || strings.TrimSpace(claims.ListenerID) == "" {
		return fmt.Errorf("raw message token missing tenant or listener")
	}
	if claims.SizeBytes <= 0 {
		return fmt.Errorf("raw message token size_bytes must be positive")
	}
	if strings.TrimSpace(claims.SHA256Hex) == "" {
		return fmt.Errorf("raw message token sha256_hex is empty")
	}
	return nil
}

// authorizeSpoolKey checks that the token names a spool key, and one of the token's own workspace.
func authorizeSpoolKey(claims *rawmessage.Claims) error {
	tenant, err := objectkey.SpoolKeyTenant(claims.SpoolKey)
	if err != nil {
		return fmt.Errorf("raw message spool key is unsafe: %w", err)
	}
	claimed, err := uuid.Parse(claims.TenantID)
	if err != nil || claimed != tenant {
		return fmt.Errorf("raw message spool key belongs to another workspace")
	}
	return nil
}

var (
	errMessageMissing      = errors.New("raw message file missing")
	errMessageInvalid      = errors.New("raw message file invalid")
	errMessageSizeMismatch = errors.New("raw message file size mismatch")
	errMessageHashMismatch = errors.New("raw message file hash mismatch")
	errSpoolUnavailable    = errors.New("raw message spool unavailable")
)

// describe looks the token's message up in the spool and checks it is the message the token
// names, by its size and digest as stored, before any of it is sent.
func (s *Service) describe(ctx context.Context, claims *rawmessage.Claims) (spool.Object, error) {
	if claims.SizeBytes > s.cfg.MaxPayloadBytes {
		return spool.Object{}, fmt.Errorf("%w: token names %d bytes, over the %d-byte limit", errMessageInvalid, claims.SizeBytes, s.cfg.MaxPayloadBytes)
	}
	startedAt := time.Now()
	object, err := s.messages.Stat(ctx, claims.SpoolKey)
	s.metrics.recordVerifyDuration(ctx, time.Since(startedAt))
	if errors.Is(err, spool.ErrNotFound) {
		return spool.Object{}, errMessageMissing
	}
	if err != nil {
		return spool.Object{}, fmt.Errorf("%w: stat: %w", errSpoolUnavailable, err)
	}
	if object.Size != claims.SizeBytes {
		return spool.Object{}, fmt.Errorf("%w: stored %d bytes, token names %d", errMessageSizeMismatch, object.Size, claims.SizeBytes)
	}
	if !strings.EqualFold(hex.EncodeToString(object.SHA256), claims.SHA256Hex) {
		return spool.Object{}, errMessageHashMismatch
	}
	return object, nil
}

func fileErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, errMessageMissing):
		return http.StatusNotFound, "missing"
	case errors.Is(err, errMessageSizeMismatch), errors.Is(err, errMessageHashMismatch):
		return http.StatusConflict, "integrity_mismatch"
	case errors.Is(err, errSpoolUnavailable):
		return http.StatusServiceUnavailable, "spool_unavailable"
	default:
		return http.StatusConflict, "invalid_file"
	}
}

func errorMessageForStatus(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "message not found"
	case http.StatusConflict:
		return "message integrity mismatch"
	case http.StatusServiceUnavailable:
		return "message temporarily unavailable"
	default:
		return http.StatusText(status)
	}
}

func tokenFailureReason(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "missing"):
		return "missing"
	case strings.Contains(msg, "malformed"):
		return "malformed"
	case strings.Contains(msg, "expired"):
		return "expired"
	case strings.Contains(msg, "kid"):
		return "kid"
	case strings.Contains(msg, "audience"):
		return "audience"
	case strings.Contains(msg, "issuer"):
		return "issuer"
	case strings.Contains(msg, "alg"):
		return "alg"
	default:
		return "invalid"
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	//nolint:errchkjson // Response headers are already committed; a write failure is not recoverable here.
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

type rawMessageMetrics struct {
	requests       otelmetric.Int64Counter
	responseBytes  otelmetric.Int64Histogram
	verifyDuration otelmetric.Float64Histogram
	tokenFailures  otelmetric.Int64Counter
}

func newRawMessageMetrics(meter otelmetric.Meter) (rawMessageMetrics, error) {
	requests, err := meter.Int64Counter(
		"corbie.raw_message.requests",
		otelmetric.WithDescription("Count of raw message HTTP requests by outcome and status."),
	)
	if err != nil {
		return rawMessageMetrics{}, fmt.Errorf("create raw message requests counter: %w", err)
	}
	responseBytes, err := meter.Int64Histogram(
		"corbie.raw_message.response_bytes",
		otelmetric.WithDescription("Raw message response sizes in bytes."),
		otelmetric.WithUnit("By"), telemetry.Size(),
	)
	if err != nil {
		return rawMessageMetrics{}, fmt.Errorf("create raw message response bytes histogram: %w", err)
	}
	verifyDuration, err := meter.Float64Histogram(
		"corbie.raw_message.verify_duration",
		otelmetric.WithDescription("Raw message file verification durations in seconds."),
		otelmetric.WithUnit("s"), telemetry.FastDuration(),
	)
	if err != nil {
		return rawMessageMetrics{}, fmt.Errorf("create raw message verify duration histogram: %w", err)
	}
	tokenFailures, err := meter.Int64Counter(
		"corbie.raw_message.token_failures",
		otelmetric.WithDescription("Count of raw message JWT verification failures by reason."),
	)
	if err != nil {
		return rawMessageMetrics{}, fmt.Errorf("create raw message token failures counter: %w", err)
	}
	return rawMessageMetrics{requests: requests, responseBytes: responseBytes, verifyDuration: verifyDuration, tokenFailures: tokenFailures}, nil
}

func (m rawMessageMetrics) recordRequest(ctx context.Context, outcome string, status int) {
	if m.requests == nil {
		return
	}
	m.requests.Add(ctx, 1, otelmetric.WithAttributes(
		attribute.String("outcome", outcome),
		attribute.Int("status", status),
	))
}

func (m rawMessageMetrics) recordBytes(ctx context.Context, bytes int64) {
	if m.responseBytes == nil {
		return
	}
	m.responseBytes.Record(ctx, bytes)
}

func (m rawMessageMetrics) recordVerifyDuration(ctx context.Context, duration time.Duration) {
	if m.verifyDuration == nil {
		return
	}
	m.verifyDuration.Record(ctx, duration.Seconds())
}

func (m rawMessageMetrics) recordTokenFailure(ctx context.Context, reason string) {
	if m.tokenFailures == nil {
		return
	}
	m.tokenFailures.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("reason", reason)))
}
