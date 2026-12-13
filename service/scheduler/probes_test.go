// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newProbeTestService(check ReadinessCheck) *Service {
	return &Service{
		logger:         slog.New(slog.DiscardHandler),
		readinessCheck: check,
	}
}

func TestSchedulerHealthzReturnsOKWhenNotReady(t *testing.T) {
	svc := newProbeTestService(nil)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/healthz", nil)
	w := httptest.NewRecorder()

	svc.probeHandler().ServeHTTP(w, req)

	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"status":"ok"}`, w.Body.String())
}

func TestSchedulerReadyzRequiresServiceReady(t *testing.T) {
	svc := newProbeTestService(nil)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
	w := httptest.NewRecorder()

	svc.probeHandler().ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.JSONEq(t, `{"status":"not_ready","failed":["startup"]}`, w.Body.String())
}

func TestSchedulerReadyzUsesBoundedReadinessCheck(t *testing.T) {
	called := false
	svc := newProbeTestService(func(ctx context.Context) error {
		called = true
		deadline, ok := ctx.Deadline()
		require.True(t, ok)
		remaining := time.Until(deadline)
		assert.Greater(t, remaining, time.Duration(0))
		assert.LessOrEqual(t, remaining, 2*time.Second)
		return nil
	})
	svc.ready.Store(true)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
	w := httptest.NewRecorder()

	svc.probeHandler().ServeHTTP(w, req)

	assert.True(t, called)
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"status":"ok"}`, w.Body.String())
}

func TestSchedulerReadyzReturnsUnavailableWhenDependencyFails(t *testing.T) {
	svc := newProbeTestService(func(context.Context) error {
		return errors.New("database unavailable")
	})
	svc.ready.Store(true)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
	w := httptest.NewRecorder()

	svc.probeHandler().ServeHTTP(w, req)

	require.Equal(t, http.StatusServiceUnavailable, w.Code)
	assert.JSONEq(t, `{"status":"not_ready","failed":["dependencies"]}`, w.Body.String())
}
