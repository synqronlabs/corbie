// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package probes

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHealthHandlerAlwaysOK(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()

	HealthHandler().ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestReadinessHandlerReturnsOKWhenReady(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()

	ReadinessHandler(Options{
		Ready: func() bool { return true },
		Checks: []Check{
			Named("database", func(context.Context) error { return nil }),
		},
	}).ServeHTTP(rec, req)

	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"status":"ok"}`, rec.Body.String())
}

func TestReadinessHandlerReportsFailedChecks(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()

	ReadinessHandler(Options{
		Ready: func() bool { return true },
		Checks: []Check{
			Named("database", func(context.Context) error { return errors.New("down") }),
			Named("nats", func(context.Context) error { return nil }),
		},
	}).ServeHTTP(rec, req)

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"status":"not_ready","failed":["database"]}`, rec.Body.String())
}

func TestReadinessHandlerReportsStartupGate(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()

	ReadinessHandler(Options{
		Ready: func() bool { return false },
	}).ServeHTTP(rec, req)

	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"status":"not_ready","failed":["startup"]}`, rec.Body.String())
}

func TestReadinessHandlerBoundsCheckContext(t *testing.T) {
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
	rec := httptest.NewRecorder()
	called := false

	ReadinessHandler(Options{
		Timeout: time.Second,
		Checks: []Check{
			Named("database", func(ctx context.Context) error {
				called = true
				deadline, ok := ctx.Deadline()
				require.True(t, ok)
				assert.LessOrEqual(t, time.Until(deadline), time.Second)
				return nil
			}),
		},
	}).ServeHTTP(rec, req)

	require.True(t, called)
	require.Equal(t, http.StatusOK, rec.Code)
}

func TestNATSReportsConsumerHealth(t *testing.T) {
	check := NATS(&natsHealthStub{connected: true, consumerErr: errors.New("consumer recovering")})

	err := check.Func(context.Background())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "consumer recovering")
}

type natsHealthStub struct {
	connected   bool
	consumerErr error
}

func (s *natsHealthStub) IsConnected() bool {
	return s.connected
}

func (s *natsHealthStub) ConsumerHealth() error {
	return s.consumerErr
}
