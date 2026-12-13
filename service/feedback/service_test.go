// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedback

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
)

func TestReadyzUsesReadinessCheck(t *testing.T) {
	svc := &Service{
		logger: slog.New(slog.DiscardHandler),
		readinessCheck: func(context.Context) error {
			return errors.New("database unavailable")
		},
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "/readyz", nil)
	require.NoError(t, err)
	rec := httptest.NewRecorder()
	svc.routes().ServeHTTP(rec, req)

	assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.JSONEq(t, `{"status":"not_ready","failed":["dependencies"]}`, rec.Body.String())
}

func TestForwardTenantOneClickRejectsNonHTTPSBeforeHTTPClient(t *testing.T) {
	transport := &recordingRoundTripper{}
	svc := &Service{
		logger:     slog.New(slog.DiscardHandler),
		httpClient: &http.Client{Transport: transport},
	}

	svc.forwardTenantOneClick(context.Background(), []string{"http://127.0.0.1/unsubscribe"})

	assert.Equal(t, 0, transport.calls)
}

func TestNewDefaultsToGuardedOneClickHTTPClient(t *testing.T) {
	svc, err := New(Options{
		Config: config.SMTPFeedback{
			OneClick: config.SMTPFeedbackOneClick{
				BaseURL: "https://feedback.example.test",
				Signing: config.HMACKeyRing{
					ActiveKID: "kid",
					Keys: []config.HMACKey{{
						KID:    "kid",
						Secret: "01234567890123456789012345678901",
					}},
				},
			},
		},
		Logger:    slog.New(slog.DiscardHandler),
		Queries:   &testLearningQueries{},
		Messaging: &messaging.Client{},
	})
	require.NoError(t, err)
	require.NotNil(t, svc.httpClient.CheckRedirect)

	err = svc.httpClient.CheckRedirect(&http.Request{}, []*http.Request{{}})
	assert.ErrorIs(t, err, http.ErrUseLastResponse)
}

func TestSignalInputFromProtoRejectsOutOfRangeSMTPStatusCode(t *testing.T) {
	_, _, err := signalInputFromProto(&events.FeedbackSignal{
		SignalId:         uuid.New().String(),
		TenantId:         uuid.New().String(),
		OccurredAtUnixMs: time.Now().UnixMilli(),
		SignalType:       events.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_SPAM_COMPLAINT,
		StreamType:       "transactional",
		SmtpStatusCode:   math.MaxInt32 + 1,
	})

	require.Error(t, err)
	assert.ErrorContains(t, err, "smtp_status_code")
}

type recordingRoundTripper struct {
	calls int
}

func (r *recordingRoundTripper) RoundTrip(*http.Request) (*http.Response, error) {
	r.calls++
	return &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(strings.NewReader("ok")),
	}, nil
}
