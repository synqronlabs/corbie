// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	ravenserver "github.com/synqronlabs/raven/server"
	"github.com/valkey-io/valkey-go"

	"corbie.sh/config"
	"corbie.sh/ratelimit"
	"corbie.sh/telemetry"
)

const submissionSourceAbuseHashTag = "{submission-source-abuse}"

type sourceAbuseControls struct {
	cfg       config.SMTPSubmissionSourceAbuse
	limiter   ratelimit.Limiter
	authLocks authLockStore
}

func (c *sourceAbuseControls) reservationTTL() time.Duration {
	if c == nil {
		return 0
	}
	return time.Duration(c.cfg.ReservationTTLSeconds) * time.Second
}

type authLockStore interface {
	IsLocked(context.Context, string) (bool, error)
	Lock(context.Context, string, time.Duration) error
	Ping(context.Context) error
	Close()
}

func newSourceAbuseControlsFromConfig(ctx context.Context, cfg config.SMTPSubmissionSourceAbuse) (*sourceAbuseControls, error) {
	resolved, err := config.ResolveSMTPSubmissionSourceAbuse(cfg)
	if err != nil {
		return nil, err
	}
	if !resolved.Enabled {
		return nil, nil
	}

	var limiter ratelimit.Limiter
	var locks authLockStore
	switch resolved.Backend {
	case "memory":
		limiter = ratelimit.NewMemoryLimiter(time.Duration(resolved.ReservationTTLSeconds) * time.Second)
		locks = newMemoryAuthLockStore()
	case "valkey":
		limiter, err = ratelimit.NewValkeyLimiter(ctx, ratelimit.ValkeyOptions{
			Addresses:         resolved.Valkey.Addresses,
			Username:          resolved.Valkey.Username,
			Password:          resolved.Valkey.Password,
			DB:                resolved.Valkey.DB,
			KeyPrefix:         resolved.Valkey.KeyPrefix,
			HashTag:           submissionSourceAbuseHashTag,
			ClientName:        "corbie-smtp-submission-source-abuse",
			ConnectTimeout:    time.Duration(resolved.Valkey.ConnectTimeoutSeconds) * time.Second,
			ReservationTTL:    time.Duration(resolved.ReservationTTLSeconds) * time.Second,
			ForceSingleClient: len(resolved.Valkey.Addresses) == 1,
			TLSCAFile:         resolved.Valkey.TLSCAFile,
			TLSServerName:     resolved.Valkey.TLSServerName,
		})
		if err != nil {
			return nil, fmt.Errorf("smtp submission source abuse controls: %w", err)
		}
		locks, err = newValkeyAuthLockStore(ctx, resolved.Valkey)
		if err != nil {
			limiter.Close()
			return nil, fmt.Errorf("smtp submission source abuse controls: %w", err)
		}
	default:
		return nil, fmt.Errorf("smtp submission source abuse controls: unsupported backend %q", resolved.Backend)
	}

	return &sourceAbuseControls{cfg: resolved, limiter: limiter, authLocks: locks}, nil
}

// ReserveSession implements the ReserveSession control-plane operation for the calling tenant.
func (c *sourceAbuseControls) ReserveSession(ctx context.Context, sourceIP string) (ratelimit.Reservation, error) {
	if c == nil || c.limiter == nil {
		return ratelimit.NoopReservation{}, nil
	}
	return c.limiter.Reserve(ctx, []ratelimit.Bucket{{
		Key:             sourceAbuseKey(sourceIP, "session"),
		RatePerMinute:   c.cfg.SessionRatePerMinute,
		Burst:           c.cfg.SessionBurst,
		TokenCost:       1,
		MaxConcurrency:  c.cfg.MaxConcurrentSessions,
		ConcurrencyCost: 1,
	}})
}

// AuthLocked implements the AuthLocked control-plane operation for the calling tenant.
func (c *sourceAbuseControls) AuthLocked(ctx context.Context, sourceIP string) (bool, error) {
	if c == nil || c.authLocks == nil {
		return false, nil
	}
	return c.authLocks.IsLocked(ctx, sourceAbuseKey(sourceIP, "auth_lock"))
}

// RecordAuthFailure implements the RecordAuthFailure control-plane operation for the calling tenant.
func (c *sourceAbuseControls) RecordAuthFailure(ctx context.Context, sourceIP string) (bool, error) {
	if c == nil || c.limiter == nil || c.authLocks == nil {
		return false, nil
	}
	_, err := c.limiter.Reserve(ctx, []ratelimit.Bucket{{
		Key:           sourceAbuseKey(sourceIP, "auth_failure"),
		RatePerMinute: c.cfg.FailedAuthRatePerMinute,
		Burst:         c.cfg.FailedAuthBurst,
		TokenCost:     1,
	}})
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, ratelimit.ErrLimited) {
		return false, fmt.Errorf("record failed authentication: %w", err)
	}
	if err := c.authLocks.Lock(ctx, sourceAbuseKey(sourceIP, "auth_lock"), time.Duration(c.cfg.AuthLockoutSeconds)*time.Second); err != nil {
		return false, fmt.Errorf("lock source after failed authentication: %w", err)
	}
	return true, nil
}

// Ping implements the Ping control-plane operation for the calling tenant.
func (c *sourceAbuseControls) Ping(ctx context.Context) error {
	if c == nil {
		return nil
	}
	if c.limiter != nil {
		if err := c.limiter.Ping(ctx); err != nil {
			return fmt.Errorf("rate limiter: %w", err)
		}
	}
	if c.authLocks != nil {
		if err := c.authLocks.Ping(ctx); err != nil {
			return fmt.Errorf("authentication lock store: %w", err)
		}
	}
	return nil
}

// Close implements the Close control-plane operation for the calling tenant.
func (c *sourceAbuseControls) Close() {
	if c == nil {
		return
	}
	if c.limiter != nil {
		c.limiter.Close()
	}
	if c.authLocks != nil {
		c.authLocks.Close()
	}
}

func sourceAbuseKey(sourceIP, kind string) string {
	sourceIP = strings.TrimSpace(sourceIP)
	if sourceIP == "" {
		sourceIP = "unknown"
	}
	return "submission:source:" + sourceIP + ":" + kind
}

func smtpSourceSessionError() *ravenserver.SMTPError {
	return &ravenserver.SMTPError{
		Code:         421,
		EnhancedCode: ravenserver.EnhancedCode{4, 7, 0},
		Message:      "service temporarily unavailable",
	}
}

func smtpSourceAuthError() error {
	return &ravenserver.SMTPError{
		Code:         454,
		EnhancedCode: ravenserver.EnhancedCode{4, 7, 0},
		Message:      "temporary authentication failure",
	}
}

type sourceAdmissionListener struct {
	net.Listener
	//nolint:containedctx // Listener-scoped context cancelled when the listener shuts down.
	ctx      context.Context
	controls *sourceAbuseControls
	logger   *slog.Logger
}

// Accept implements the Accept control-plane operation for the calling tenant.
func (l *sourceAdmissionListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.controls == nil {
			return conn, nil
		}

		sourceIP := "unknown"
		if remoteAddr := conn.RemoteAddr(); remoteAddr != nil {
			sourceIP = telemetry.HostFromAddr(remoteAddr.String())
		}
		reservation, refusal := l.admit(sourceIP)
		if refusal != nil {
			l.reject(conn, sourceIP, refusal)
			continue
		}
		return newSourceAdmissionConn(conn, reservation, l.controls.reservationTTL(), sourceIP, l.logger), nil
	}
}

// sourceRefusal is why a connection was not admitted. err is set when a backend failed rather than
// the source being locked or over its rate.
type sourceRefusal struct {
	reason string
	err    error
}

// admit checks the source's authentication lock and reserves its session budget. A backend failure
// refuses the connection like a limit does, but under its own reason and with its error, so an
// outage is not mistaken for abuse.
func (l *sourceAdmissionListener) admit(sourceIP string) (ratelimit.RenewableReservation, *sourceRefusal) {
	locked, err := l.controls.AuthLocked(l.ctx, sourceIP)
	if err != nil {
		return nil, &sourceRefusal{"source_abuse_backend_error", fmt.Errorf("check source authentication lock: %w", err)}
	}
	if locked {
		return nil, &sourceRefusal{reason: "source_locked"}
	}
	reservation, err := l.controls.ReserveSession(l.ctx, sourceIP)
	if errors.Is(err, ratelimit.ErrLimited) {
		return nil, &sourceRefusal{reason: "source_rate_limited"}
	}
	if err != nil {
		return nil, &sourceRefusal{"source_abuse_backend_error", fmt.Errorf("reserve source session: %w", err)}
	}
	renewable, ok := reservation.(ratelimit.RenewableReservation)
	if !ok {
		if err := reservation.Release(context.Background()); err != nil {
			return nil, &sourceRefusal{"source_reservation_not_renewable", fmt.Errorf("release source reservation: %w", err)}
		}
		return nil, &sourceRefusal{reason: "source_reservation_not_renewable"}
	}
	return renewable, nil
}

// reject answers a refused connection with a generic temporary failure and closes it. A backend
// failure is logged as an error with its cause; a locked or rate-limited source is a warning.
func (l *sourceAdmissionListener) reject(conn net.Conn, sourceIP string, refusal *sourceRefusal) {
	if l.logger != nil {
		logger := telemetry.LoggerWithTrace(l.logger, l.ctx)
		if refusal.err != nil {
			logger.Error("rejected smtp submission connection; client may retry",
				"reason", refusal.reason, "remote_ip", sourceIP, "err", refusal.err)
		} else {
			logger.Warn("rejected smtp submission connection", "reason", refusal.reason, "remote_ip", sourceIP)
		}
	}
	_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	err := smtpSourceSessionError()
	_, _ = io.WriteString(conn, fmt.Sprintf("%d %s %s\r\n", err.Code, err.EnhancedCode.String(), err.Message))
	_ = conn.Close()
}

type sourceAdmissionConn struct {
	net.Conn
	reservation ratelimit.RenewableReservation
	cancel      context.CancelFunc
	logger      *slog.Logger
	closeOnce   sync.Once
}

// newSourceAdmissionConn holds reservation for conn's lifetime, renewing it every third of ttl.
// logger is nil or carries the connection's source address.
func newSourceAdmissionConn(conn net.Conn, reservation ratelimit.RenewableReservation, ttl time.Duration, sourceIP string, logger *slog.Logger) *sourceAdmissionConn {
	ctx, cancel := context.WithCancel(context.Background())
	if logger != nil {
		logger = logger.With("remote_ip", sourceIP)
	}
	c := &sourceAdmissionConn{
		Conn:        conn,
		reservation: reservation,
		cancel:      cancel,
		logger:      logger,
	}
	if ttl > 0 {
		go c.renew(ctx, ttl)
	}
	return c
}

func (c *sourceAdmissionConn) renew(ctx context.Context, ttl time.Duration) {
	interval := ttl / 3
	if interval <= 0 {
		interval = time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			renewCtx, cancel := context.WithTimeout(ctx, interval)
			err := c.reservation.Renew(renewCtx)
			cancel()
			if err != nil {
				if c.logger != nil {
					c.logger.Warn("closing smtp submission connection after source reservation renewal failed", "err", err)
				}
				_ = c.Close()
				return
			}
		}
	}
}

// Close implements the Close control-plane operation for the calling tenant.
func (c *sourceAdmissionConn) Close() error {
	var closeErr error
	c.closeOnce.Do(func() {
		c.cancel()
		closeErr = c.Conn.Close()
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := c.reservation.Release(releaseCtx); err != nil && c.logger != nil {
			c.logger.Warn("failed to release smtp submission source reservation; it lapses at its TTL", "err", err)
		}
	})
	return closeErr
}

type memoryAuthLockStore struct {
	mu      sync.Mutex
	locked  map[string]time.Time
	nowFunc func() time.Time
}

func newMemoryAuthLockStore() *memoryAuthLockStore {
	return &memoryAuthLockStore{locked: make(map[string]time.Time), nowFunc: time.Now}
}

// IsLocked implements the IsLocked control-plane operation for the calling tenant.
func (s *memoryAuthLockStore) IsLocked(_ context.Context, key string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	expiresAt, ok := s.locked[key]
	if !ok {
		return false, nil
	}
	if !s.nowFunc().Before(expiresAt) {
		delete(s.locked, key)
		return false, nil
	}
	return true, nil
}

// Lock implements the Lock control-plane operation for the calling tenant.
func (s *memoryAuthLockStore) Lock(_ context.Context, key string, duration time.Duration) error {
	s.mu.Lock()
	s.locked[key] = s.nowFunc().Add(duration)
	s.mu.Unlock()
	return nil
}

// Ping implements the Ping control-plane operation for the calling tenant.
func (*memoryAuthLockStore) Ping(context.Context) error { return nil }

// Close implements the Close control-plane operation for the calling tenant.
func (*memoryAuthLockStore) Close() {}

type valkeyAuthLockStore struct {
	client valkey.Client
	prefix string
}

func newValkeyAuthLockStore(ctx context.Context, cfg config.SMTPSubmissionSourceAbuseValkey) (*valkeyAuthLockStore, error) {
	tlsCfg, err := ratelimit.ValkeyTLSConfig(cfg.TLSCAFile, cfg.TLSServerName)
	if err != nil {
		return nil, fmt.Errorf("auth lock valkey tls: %w", err)
	}
	client, err := valkey.NewClient(valkey.ClientOption{
		InitAddress:       cfg.Addresses,
		Username:          cfg.Username,
		Password:          cfg.Password,
		SelectDB:          cfg.DB,
		ClientName:        "corbie-smtp-submission-auth-lock",
		Dialer:            net.Dialer{Timeout: time.Duration(cfg.ConnectTimeoutSeconds) * time.Second},
		DisableCache:      true,
		ForceSingleClient: len(cfg.Addresses) == 1,
		TLSConfig:         tlsCfg,
	})
	if err != nil {
		return nil, fmt.Errorf("auth lock valkey client: %w", err)
	}
	store := &valkeyAuthLockStore{client: client, prefix: strings.Trim(strings.TrimSpace(cfg.KeyPrefix), ":")}
	if err := store.Ping(ctx); err != nil {
		client.Close()
		return nil, err
	}
	return store, nil
}

// IsLocked implements the IsLocked control-plane operation for the calling tenant.
func (s *valkeyAuthLockStore) IsLocked(ctx context.Context, key string) (bool, error) {
	count, err := s.client.Do(ctx, s.client.B().Exists().Key(s.key(key)).Build()).AsInt64()
	if err != nil {
		return false, fmt.Errorf("check auth lock: %w", err)
	}
	return count > 0, nil
}

// Lock implements the Lock control-plane operation for the calling tenant.
func (s *valkeyAuthLockStore) Lock(ctx context.Context, key string, duration time.Duration) error {
	if err := s.client.Do(ctx, s.client.B().Set().Key(s.key(key)).Value("1").Px(duration).Build()).Error(); err != nil {
		return fmt.Errorf("set auth lock: %w", err)
	}
	return nil
}

// Ping implements the Ping control-plane operation for the calling tenant.
func (s *valkeyAuthLockStore) Ping(ctx context.Context) error {
	if s == nil || s.client == nil {
		return fmt.Errorf("auth lock valkey client is nil")
	}
	if err := s.client.Do(ctx, s.client.B().Ping().Build()).Error(); err != nil {
		return fmt.Errorf("ping auth lock valkey: %w", err)
	}
	return nil
}

// Close implements the Close control-plane operation for the calling tenant.
func (s *valkeyAuthLockStore) Close() {
	if s != nil && s.client != nil {
		s.client.Close()
	}
}

func (s *valkeyAuthLockStore) key(raw string) string {
	raw = strings.NewReplacer(" ", "_", "\n", "_", "\r", "_", "\t", "_").Replace(strings.TrimSpace(raw))
	if s.prefix == "" {
		return submissionSourceAbuseHashTag + ":" + raw
	}
	return s.prefix + ":" + submissionSourceAbuseHashTag + ":" + raw
}
