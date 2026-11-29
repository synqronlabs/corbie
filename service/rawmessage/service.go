package rawmessage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/config"
	rawmessage "corbie.sh/rawtoken"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

const instrumentationName = "github.com/synqronlabs/mxraven/internal/services/raw-message"

const maxBearerTokenBytes = 16 * 1024

// Options configures the raw-message HTTP service: resolved config,
// environment, logger, spool root, and readiness gate.
type Options struct {
	Config         config.RawMessageHTTP
	Env            string
	Logger         *slog.Logger
	SpoolRoot      string
	ReadinessCheck func(context.Context) error
}

// Service serves stored raw messages over HTTP with bearer-token auth and
// spool-root confinement. Use New to construct; ListenAndServe runs it.
type Service struct {
	cfg            config.RawMessageHTTP
	logger         *slog.Logger
	server         *http.Server
	addr           string
	spoolRoot      string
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

	spoolRoot := strings.TrimSpace(opts.SpoolRoot)
	if spoolRoot == "" {
		return nil, fmt.Errorf("raw message spool root is empty")
	}
	cleanSpoolRoot, err := filepath.Abs(filepath.Clean(spoolRoot))
	if err != nil {
		return nil, fmt.Errorf("raw message spool root: %w", err)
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
		spoolRoot:      cleanSpoolRoot,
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
	startedAt := time.Now()

	status := http.StatusOK
	outcome := "delivered"
	var taskID string
	var tenantID string
	var listenerID string
	var bytesServed int64
	defer func() {
		s.metrics.recordRequest(ctx, outcome, status)
		logger.InfoContext(ctx,
			"raw message request completed",
			"task_id", taskID,
			"tenant_id", tenantID,
			"listener_id", listenerID,
			"status", status,
			"outcome", outcome,
			"remote_ip_hash", telemetry.HashLogValue(telemetry.HostFromAddr(r.RemoteAddr)),
			"bytes", bytesServed,
			"duration_ms", time.Since(startedAt).Milliseconds(),
		)
	}()

	name := r.PathValue("name")
	requestTaskID, ok := strings.CutSuffix(name, ".eml")
	if !ok || strings.TrimSpace(requestTaskID) == "" {
		status = http.StatusNotFound
		outcome = "bad_path"
		writeError(w, status, "message not found")
		return
	}
	taskID = requestTaskID

	claims, err := s.verifyRequestToken(r)
	if err != nil {
		status = http.StatusUnauthorized
		outcome = "auth_failed"
		s.metrics.recordTokenFailure(ctx, tokenFailureReason(err))
		writeError(w, status, "unauthorized")
		return
	}
	taskID = claims.TaskID
	tenantID = claims.TenantID
	listenerID = claims.ListenerID

	if err := authorizeClaimsForRequest(claims, requestTaskID); err != nil {
		status = http.StatusForbidden
		outcome = "forbidden"
		writeError(w, status, "forbidden")
		return
	}
	filePath, err := s.resolveSpoolPath(claims.SpoolKey)
	if err != nil {
		status = http.StatusForbidden
		outcome = "unsafe_spool_key"
		writeError(w, status, "forbidden")
		return
	}
	file, info, err := s.openAndVerify(ctx, filePath, claims)
	if err != nil {
		status, outcome = fileErrorStatus(err)
		writeError(w, status, errorMessageForStatus(status))
		return
	}
	defer func() {
		_ = file.Close()
	}()

	bytesServed = info.Size()
	w.Header().Set("Content-Type", "message/rfc822")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", claims.TaskID+".eml"))
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	s.metrics.recordBytes(ctx, bytesServed)
	http.ServeContent(w, r, claims.TaskID+".eml", info.ModTime(), file)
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

func (s *Service) resolveSpoolPath(spoolKey string) (string, error) {
	spoolKey = strings.TrimSpace(spoolKey)
	if spoolKey == "" || strings.Contains(spoolKey, "\\") {
		return "", fmt.Errorf("raw message spool key is invalid")
	}
	cleanKey := path.Clean(spoolKey)
	if cleanKey == "." || cleanKey != spoolKey || strings.HasPrefix(cleanKey, "../") || strings.HasPrefix(cleanKey, "/") {
		return "", fmt.Errorf("raw message spool key is unsafe")
	}
	absPath, err := filepath.Abs(filepath.Join(s.spoolRoot, filepath.FromSlash(cleanKey)))
	if err != nil {
		return "", fmt.Errorf("raw message spool path: %w", err)
	}
	rel, err := filepath.Rel(s.spoolRoot, absPath)
	if err != nil {
		return "", fmt.Errorf("raw message spool path relative to root: %w", err)
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("raw message spool path escapes root")
	}
	return absPath, nil
}

var (
	errMessageMissing      = errors.New("raw message file missing")
	errMessageInvalid      = errors.New("raw message file invalid")
	errMessageSizeMismatch = errors.New("raw message file size mismatch")
	errMessageHashMismatch = errors.New("raw message file hash mismatch")
)

func (s *Service) openAndVerify(ctx context.Context, filePath string, claims *rawmessage.Claims) (*os.File, os.FileInfo, error) {
	if claims.SizeBytes > s.cfg.MaxPayloadBytes {
		return nil, nil, errMessageInvalid
	}
	file, err := os.Open(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, errMessageMissing
		}
		return nil, nil, fmt.Errorf("%w: open", errMessageInvalid)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("%w: stat", errMessageInvalid)
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, errMessageInvalid
	}
	if info.Size() != claims.SizeBytes {
		_ = file.Close()
		return nil, nil, errMessageSizeMismatch
	}
	startedAt := time.Now()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("%w: hash", errMessageInvalid)
	}
	s.metrics.recordVerifyDuration(ctx, time.Since(startedAt))
	if !strings.EqualFold(hex.EncodeToString(hash.Sum(nil)), claims.SHA256Hex) {
		_ = file.Close()
		return nil, nil, errMessageHashMismatch
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("%w: seek", errMessageInvalid)
	}
	return file, info, nil
}

func fileErrorStatus(err error) (int, string) {
	switch {
	case errors.Is(err, errMessageMissing):
		return http.StatusNotFound, "missing"
	case errors.Is(err, errMessageSizeMismatch), errors.Is(err, errMessageHashMismatch):
		return http.StatusConflict, "integrity_mismatch"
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
	verifyDuration otelmetric.Int64Histogram
	tokenFailures  otelmetric.Int64Counter
}

func newRawMessageMetrics(meter otelmetric.Meter) (rawMessageMetrics, error) {
	requests, err := meter.Int64Counter(
		"mxraven.raw_message.requests_total",
		otelmetric.WithDescription("Count of raw message HTTP requests by outcome and status."),
	)
	if err != nil {
		return rawMessageMetrics{}, fmt.Errorf("create raw message requests counter: %w", err)
	}
	responseBytes, err := meter.Int64Histogram(
		"mxraven.raw_message.response_bytes",
		otelmetric.WithDescription("Raw message response sizes in bytes."),
		otelmetric.WithUnit("By"),
	)
	if err != nil {
		return rawMessageMetrics{}, fmt.Errorf("create raw message response bytes histogram: %w", err)
	}
	verifyDuration, err := meter.Int64Histogram(
		"mxraven.raw_message.verify_duration",
		otelmetric.WithDescription("Raw message file verification durations in milliseconds."),
		otelmetric.WithUnit("ms"),
	)
	if err != nil {
		return rawMessageMetrics{}, fmt.Errorf("create raw message verify duration histogram: %w", err)
	}
	tokenFailures, err := meter.Int64Counter(
		"mxraven.raw_message.token_failures_total",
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
	m.verifyDuration.Record(ctx, duration.Milliseconds())
}

func (m rawMessageMetrics) recordTokenFailure(ctx context.Context, reason string) {
	if m.tokenFailures == nil {
		return
	}
	m.tokenFailures.Add(ctx, 1, otelmetric.WithAttributes(attribute.String("reason", reason)))
}
