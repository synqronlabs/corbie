// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/sasl"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel"

	"corbie.sh/config"
	"corbie.sh/ratelimit"
	"corbie.sh/telemetry"
)

func TestSourceAbuseSessionConcurrencyReleased(t *testing.T) {
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{
		Enabled:               true,
		SessionRatePerMinute:  6000,
		SessionBurst:          100,
		MaxConcurrentSessions: 1,
	})

	reservation, err := controls.ReserveSession(context.Background(), "203.0.113.10")
	require.NoError(t, err)
	_, err = controls.ReserveSession(context.Background(), "203.0.113.10")
	require.ErrorIs(t, err, ratelimit.ErrLimited)

	require.NoError(t, reservation.Release(context.Background()))
	_, err = controls.ReserveSession(context.Background(), "203.0.113.10")
	require.NoError(t, err)
}

func TestSourceAbuseSessionRateIsPerSourceIP(t *testing.T) {
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{
		Enabled:               true,
		SessionRatePerMinute:  1,
		SessionBurst:          1,
		MaxConcurrentSessions: 10,
	})

	reservation, err := controls.ReserveSession(context.Background(), "203.0.113.10")
	require.NoError(t, err)
	require.NoError(t, reservation.Release(context.Background()))
	_, err = controls.ReserveSession(context.Background(), "203.0.113.10")
	require.ErrorIs(t, err, ratelimit.ErrLimited)

	_, err = controls.ReserveSession(context.Background(), "203.0.113.11")
	require.NoError(t, err)
}

func TestSourceAbuseFailedAuthenticationTriggersTemporaryLock(t *testing.T) {
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{
		Enabled:                 true,
		FailedAuthRatePerMinute: 1,
		FailedAuthBurst:         1,
		AuthLockoutSeconds:      30,
	})

	locked, err := controls.RecordAuthFailure(context.Background(), "203.0.113.10")
	require.NoError(t, err)
	assert.False(t, locked)
	locked, err = controls.RecordAuthFailure(context.Background(), "203.0.113.10")
	require.NoError(t, err)
	assert.True(t, locked)

	locked, err = controls.AuthLocked(context.Background(), "203.0.113.10")
	require.NoError(t, err)
	assert.True(t, locked)
	locked, err = controls.AuthLocked(context.Background(), "203.0.113.11")
	require.NoError(t, err)
	assert.False(t, locked)
}

func TestSourceAbuseValkeyInitializationFailsClosed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	controls, err := newSourceAbuseControlsFromConfig(ctx, config.SMTPSubmissionSourceAbuse{
		Enabled: true,
		Backend: "valkey",
		Valkey: config.SMTPSubmissionSourceAbuseValkey{
			Addresses:             []string{"127.0.0.1:0"},
			ConnectTimeoutSeconds: 1,
		},
	})

	require.Error(t, err)
	assert.Nil(t, controls)
}

func TestMemoryAuthLockExpires(t *testing.T) {
	store := newMemoryAuthLockStore()
	now := time.Now()
	store.nowFunc = func() time.Time { return now }
	require.NoError(t, store.Lock(context.Background(), "source", time.Minute))

	locked, err := store.IsLocked(context.Background(), "source")
	require.NoError(t, err)
	assert.True(t, locked)

	now = now.Add(time.Minute)
	locked, err = store.IsLocked(context.Background(), "source")
	require.NoError(t, err)
	assert.False(t, locked)
}

func TestVerifyCredentialsChecksSourceLockBeforeCredentialLookup(t *testing.T) {
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{Enabled: true})
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	sourceIP := telemetry.HostFromAddr(remoteAddr(conn))
	require.NoError(t, controls.authLocks.Lock(context.Background(), sourceAbuseKey(sourceIP, "auth_lock"), time.Minute))
	verifier := &countingAuthVerifier{}
	ctx, sessionSpan := otel.Tracer("smtp-submission-test").Start(context.Background(), "session")
	sess := &session{
		logger:      slog.New(slog.DiscardHandler),
		tracer:      otel.Tracer("smtp-submission-test"),
		ctx:         ctx,
		span:        sessionSpan,
		conn:        conn,
		auth:        verifier,
		sourceAbuse: controls,
	}

	err := sess.verifyCredentials("PLAIN", &sasl.Credentials{AuthenticationID: "user", Password: "secret"})

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 454, smtpErr.Code)
	assert.Equal(t, 0, verifier.calls)
}

func TestVerifyCredentialsReturnsTemporaryErrorWhenFailureBudgetExceeded(t *testing.T) {
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{
		Enabled:                 true,
		FailedAuthRatePerMinute: 1,
		FailedAuthBurst:         1,
	})
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	verifier := &countingAuthVerifier{err: errInvalidCredentials}
	ctx, sessionSpan := otel.Tracer("smtp-submission-test").Start(context.Background(), "session")
	sess := &session{
		logger:      slog.New(slog.DiscardHandler),
		tracer:      otel.Tracer("smtp-submission-test"),
		ctx:         ctx,
		span:        sessionSpan,
		conn:        conn,
		auth:        verifier,
		sourceAbuse: controls,
	}
	credentials := &sasl.Credentials{AuthenticationID: "user", Password: "wrong"}

	err := sess.verifyCredentials("PLAIN", credentials)
	require.ErrorIs(t, err, errInvalidCredentials)
	err = sess.verifyCredentials("PLAIN", credentials)

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 454, smtpErr.Code)
	assert.Equal(t, 2, verifier.calls)
}

func TestSourceAdmissionListenerRejectsLockedSourceWithTemporaryError(t *testing.T) {
	controls := newMemorySourceAbuseControls(t, config.SMTPSubmissionSourceAbuse{Enabled: true})
	require.NoError(t, controls.authLocks.Lock(context.Background(), sourceAbuseKey("127.0.0.1", "auth_lock"), time.Minute))
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()
	admission := &sourceAdmissionListener{
		Listener: listener,
		ctx:      context.Background(),
		controls: controls,
		logger:   slog.New(slog.DiscardHandler),
	}

	accepted := make(chan net.Conn, 1)
	go func() {
		conn, _ := admission.Accept()
		accepted <- conn
	}()
	client, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	require.NoError(t, err)
	defer func() { _ = client.Close() }()
	response, err := bufio.NewReader(client).ReadString('\n')
	require.NoError(t, err)
	assert.Equal(t, "421 4.7.0 service temporarily unavailable\r\n", response)
	select {
	case conn := <-accepted:
		if conn != nil {
			_ = conn.Close()
		}
		t.Fatal("locked connection was accepted")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSourceAdmissionConnectionReleasesReservationOnce(t *testing.T) {
	reservation := &countingReservation{}
	serverSide, clientSide := net.Pipe()
	defer func() { _ = clientSide.Close() }()
	conn := newSourceAdmissionConn(serverSide, reservation, 0, "192.0.2.1", nil)

	require.NoError(t, conn.Close())
	require.NoError(t, conn.Close())
	assert.Equal(t, 1, reservation.releases)
}

func newMemorySourceAbuseControls(t *testing.T, cfg config.SMTPSubmissionSourceAbuse) *sourceAbuseControls {
	t.Helper()
	cfg.Backend = "memory"
	controls, err := newSourceAbuseControlsFromConfig(context.Background(), cfg)
	require.NoError(t, err)
	require.NotNil(t, controls)
	t.Cleanup(controls.Close)
	return controls
}

type countingAuthVerifier struct {
	calls int
	err   error
}

func (v *countingAuthVerifier) Verify(context.Context, *sasl.Credentials) (authResult, error) {
	v.calls++
	if v.err != nil {
		return authResult{}, v.err
	}
	return authResult{}, errors.New("unexpected credential lookup")
}

type countingReservation struct {
	releases int
}

func (r *countingReservation) Renew(context.Context) error { return nil }

func (r *countingReservation) Release(context.Context) error {
	r.releases++
	return nil
}

type failingAuthLocks struct{ err error }

func (l failingAuthLocks) IsLocked(context.Context, string) (bool, error)  { return false, l.err }
func (failingAuthLocks) Lock(context.Context, string, time.Duration) error { return nil }
func (failingAuthLocks) Ping(context.Context) error                        { return nil }
func (failingAuthLocks) Close()                                            {}

type failingSourceLimiter struct{ err error }

func (l failingSourceLimiter) Reserve(context.Context, []ratelimit.Bucket) (ratelimit.Reservation, error) {
	return nil, l.err
}
func (failingSourceLimiter) Ping(context.Context) error { return nil }
func (failingSourceLimiter) Close()                     {}

func TestSourceAdmissionListenerKeepsABackendFailureApartFromALimit(t *testing.T) {
	outage := errors.New("valkey: connection refused")
	tests := []struct {
		name     string
		controls *sourceAbuseControls
		reason   string
		level    string
		cause    string
	}{
		{
			name:     "lock check fails",
			controls: &sourceAbuseControls{authLocks: failingAuthLocks{err: outage}},
			reason:   "source_abuse_backend_error", level: "ERROR", cause: outage.Error(),
		},
		{
			name:     "session reservation fails",
			controls: &sourceAbuseControls{limiter: failingSourceLimiter{err: outage}},
			reason:   "source_abuse_backend_error", level: "ERROR", cause: outage.Error(),
		},
		{
			name:     "source over its rate",
			controls: &sourceAbuseControls{limiter: failingSourceLimiter{err: &ratelimit.Error{Bucket: "session"}}},
			reason:   "source_rate_limited", level: "WARN",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			response := admitOneConnection(t, tt.controls, slog.New(slog.NewJSONHandler(&logs, nil)))

			assert.Equal(t, "421 4.7.0 service temporarily unavailable\r\n", response)
			out := logs.String()
			assert.Contains(t, out, `"level":"`+tt.level+`"`)
			assert.Contains(t, out, `"reason":"`+tt.reason+`"`)
			assert.Contains(t, out, `"remote_ip":"127.0.0.1"`)
			if tt.cause != "" {
				assert.Contains(t, out, tt.cause)
			} else {
				assert.NotContains(t, out, `"err"`)
			}
		})
	}
}

// admitOneConnection dials a listener guarded by controls and returns the line it answers with.
func admitOneConnection(t *testing.T, controls *sourceAbuseControls, logger *slog.Logger) string {
	t.Helper()
	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	admission := &sourceAdmissionListener{Listener: listener, ctx: context.Background(), controls: controls, logger: logger}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if conn, err := admission.Accept(); err == nil {
			_ = conn.Close()
		}
	}()
	client, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", listener.Addr().String())
	require.NoError(t, err)
	defer func() { _ = client.Close() }()
	response, err := bufio.NewReader(client).ReadString('\n')
	require.NoError(t, err)
	_ = listener.Close()
	<-done
	return response
}

func TestSourceAdmissionConnectionLogsReleaseFailureWithItsSource(t *testing.T) {
	var logs bytes.Buffer
	serverSide, clientSide := net.Pipe()
	defer func() { _ = clientSide.Close() }()
	reservation := &failingReleaseReservation{err: errors.New("valkey: timeout")}
	conn := newSourceAdmissionConn(serverSide, reservation, 0, "192.0.2.1", slog.New(slog.NewJSONHandler(&logs, nil)))

	require.NoError(t, conn.Close())

	assert.Contains(t, logs.String(), `"remote_ip":"192.0.2.1"`)
	assert.Contains(t, logs.String(), "valkey: timeout")
}

type failingReleaseReservation struct{ err error }

func (r *failingReleaseReservation) Renew(context.Context) error   { return nil }
func (r *failingReleaseReservation) Release(context.Context) error { return r.err }
