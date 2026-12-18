// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedback

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"uuid"

	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	oteltrace "go.opentelemetry.io/otel/trace"

	"corbie.sh/config"
	"corbie.sh/credentials"
	db "corbie.sh/store/postgres/gen"
)

func TestHandleLearningRequestReportsTraceIDWhenEvidenceIsMissing(t *testing.T) {
	tenantID := uuid.New()
	secret := "learn-secret"
	hash, err := credentials.Hash(secret)
	require.NoError(t, err)
	queries := &testLearningQueries{
		credentials: []db.ListenerCredential{{
			TenantID:   tenantID,
			Username:   "crb_tx_demo",
			SecretHash: hash,
		}},
	}
	svc := testLearningService(t, queries, &recordingLearningEvidenceStore{}, NewRspamdLearningBridge(&recordingRspamdLearner{}))

	tracer := sdktrace.NewTracerProvider().Tracer("test")
	ctx, span := tracer.Start(t.Context(), "learn")
	defer span.End()

	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/feedback/learn/spam", bytesReader([]byte("Subject: learn\r\n\r\nbody\r\n")))
	req.SetBasicAuth("crb_tx_demo", secret)
	recorder := httptest.NewRecorder()

	svc.handleLearningRequest(recorder, req, LearningDispositionSpam)

	require.Equal(t, http.StatusNotFound, recorder.Code)
	var body map[string]string
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	assert.Equal(t, "message evidence not found", body["error"])
	assert.NotEqual(t, oteltrace.TraceID{}, span.SpanContext().TraceID())
	assert.Equal(t, span.SpanContext().TraceID().String(), body["trace_id"])
}

func TestProcessLearningRequestLearnsVerifiedTenantMessage(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	secret := "learn-secret"
	hash, err := credentials.Hash(secret)
	require.NoError(t, err)
	raw := []byte("Subject: learn\r\n\r\nbody\r\n")
	rawHash := sha256.Sum256(raw)
	learner := &recordingRspamdLearner{}
	evidence := &recordingLearningEvidenceStore{
		result: learningEvidence{
			TenantID:    tenantID,
			ListenerID:  listenerID,
			HashKind:    learningHashRendered,
			Direction:   "MAIL_DIRECTION_OUTBOUND",
			StreamType:  "MAIL_STREAM_TYPE_TRANSACTIONAL",
			EventID:     uuid.New(),
			MessageRef:  "msg_123",
			MatchedHash: rawHash,
		},
		found: true,
	}
	queries := &testLearningQueries{
		credentials: []db.ListenerCredential{{
			TenantID:   tenantID,
			Username:   "crb_tx_demo",
			SecretHash: hash,
		}},
	}
	svc := testLearningService(t, queries, evidence, NewRspamdLearningBridge(learner))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/feedback/learn/spam", bytesReader(raw))
	req.SetBasicAuth("crb_tx_demo", secret)
	resp, err := svc.processLearningRequest(req.Context(), req, LearningDispositionSpam)
	require.NoError(t, err)

	assert.Equal(t, LearningDispositionSpam, resp.Disposition)
	assert.Equal(t, tenantID, resp.TenantID)
	assert.Equal(t, listenerID, resp.ListenerID)
	assert.Equal(t, learningHashRendered, resp.MatchedHashKind)
	require.Len(t, evidence.calls, 1)
	assert.Equal(t, tenantID, evidence.calls[0].TenantID)
	assert.Equal(t, rawHash, evidence.calls[0].Hash)
	require.Len(t, learner.calls, 1)
	assert.Equal(t, raw, learner.calls[0].rawMIME)
	assert.Equal(t, tenantID.String()+":"+listenerID.String(), learner.calls[0].user)
	require.Len(t, queries.learningInserts, 1)
	assert.Equal(t, tenantID, queries.learningInserts[0].TenantID)
	assert.Equal(t, listenerID, *queries.learningInserts[0].ListenerID)
	assert.Equal(t, string(LearningDispositionSpam), queries.learningInserts[0].Disposition)
	assert.Equal(t, learningHashRendered, queries.learningInserts[0].MatchedHashKind)
	assert.Equal(t, rawHash[:], queries.learningInserts[0].MatchedHash)
	require.Len(t, queries.learningUpdates, 1)
	assert.Equal(t, "learned", queries.learningUpdates[0].Status)
}

func TestProcessLearningRequestRejectsMissingEvidence(t *testing.T) {
	secret := "learn-secret"
	hash, err := credentials.Hash(secret)
	require.NoError(t, err)
	svc := testLearningService(t, &testLearningQueries{
		credentials: []db.ListenerCredential{{
			TenantID:   uuid.New(),
			Username:   "crb_tx_demo",
			SecretHash: hash,
		}},
	}, &recordingLearningEvidenceStore{}, NewRspamdLearningBridge(&recordingRspamdLearner{}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/feedback/learn/ham", bytesReader([]byte("Subject: x\r\n\r\nbody\r\n")))
	req.SetBasicAuth("crb_tx_demo", secret)
	_, err = svc.processLearningRequest(req.Context(), req, LearningDispositionHam)
	require.ErrorIs(t, err, errLearningEvidenceMiss)
}

func TestProcessLearningRequestRejectsAmbiguousCredentials(t *testing.T) {
	secret := "learn-secret"
	hash, err := credentials.Hash(secret)
	require.NoError(t, err)
	svc := testLearningService(t, &testLearningQueries{
		credentials: []db.ListenerCredential{
			{TenantID: uuid.New(), Username: "crb_tx_demo", SecretHash: hash},
			{TenantID: uuid.New(), Username: "crb_tx_demo", SecretHash: hash},
		},
	}, &recordingLearningEvidenceStore{}, NewRspamdLearningBridge(&recordingRspamdLearner{}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/feedback/learn/spam", bytesReader([]byte("Subject: x\r\n\r\nbody\r\n")))
	req.SetBasicAuth("crb_tx_demo", secret)
	_, err = svc.processLearningRequest(req.Context(), req, LearningDispositionSpam)
	require.ErrorIs(t, err, errLearningAmbiguousAuth)
}

func TestProcessLearningRequestMarksAuditFailedWhenRspamdFails(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	secret := "learn-secret"
	hash, err := credentials.Hash(secret)
	require.NoError(t, err)
	raw := []byte("Subject: learn\r\n\r\nbody\r\n")
	rawHash := sha256.Sum256(raw)
	queries := &testLearningQueries{
		credentials: []db.ListenerCredential{{
			TenantID:   tenantID,
			Username:   "crb_tx_demo",
			SecretHash: hash,
		}},
	}
	svc := testLearningService(t, queries, &recordingLearningEvidenceStore{
		result: learningEvidence{
			TenantID:    tenantID,
			ListenerID:  listenerID,
			HashKind:    learningHashRendered,
			Direction:   "MAIL_DIRECTION_OUTBOUND",
			StreamType:  "MAIL_STREAM_TYPE_TRANSACTIONAL",
			EventID:     uuid.New(),
			MessageRef:  "msg_123",
			MatchedHash: rawHash,
		},
		found: true,
	}, NewRspamdLearningBridge(&recordingRspamdLearner{err: errors.New("rspamd unavailable")}))

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/feedback/learn/spam", bytesReader(raw))
	req.SetBasicAuth("crb_tx_demo", secret)
	_, err = svc.processLearningRequest(req.Context(), req, LearningDispositionSpam)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "rspamd learning failed")
	require.Len(t, queries.learningInserts, 1)
	require.Len(t, queries.learningUpdates, 1)
	assert.Equal(t, "failed", queries.learningUpdates[0].Status)
	require.NotNil(t, queries.learningUpdates[0].ErrorText)
	assert.Contains(t, *queries.learningUpdates[0].ErrorText, "rspamd unavailable")
}

func TestProcessLearningRequestAppliesPreAuthRateLimit(t *testing.T) {
	svc := testLearningService(t, &testLearningQueries{}, &recordingLearningEvidenceStore{}, nil)
	svc.learningLimiter = newLearningLimiter(config.SMTPFeedbackLearning{
		PreAuthRatePerMinute: 1,
		PreAuthBurst:         1,
		TenantRatePerMinute:  1000,
		TenantBurst:          1000,
		MaxConcurrency:       1,
	})

	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/feedback/learn/spam", bytesReader([]byte("Subject: x\r\n\r\nbody\r\n")))
	req.SetBasicAuth("crb_tx_demo", "bad-secret")
	_, err := svc.processLearningRequest(req.Context(), req, LearningDispositionSpam)
	require.ErrorIs(t, err, errLearningUnauthorized)

	req = httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/feedback/learn/spam", bytesReader([]byte("Subject: x\r\n\r\nbody\r\n")))
	req.SetBasicAuth("crb_tx_demo", "bad-secret")
	_, err = svc.processLearningRequest(req.Context(), req, LearningDispositionSpam)
	require.ErrorIs(t, err, errLearningRateLimited)
}

func TestHandleLearningRequestMapsErrors(t *testing.T) {
	svc := testLearningService(t, &testLearningQueries{}, &recordingLearningEvidenceStore{}, nil)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/feedback/learn/spam", bytesReader([]byte("Subject: x\r\n\r\nbody\r\n")))
	rec := httptest.NewRecorder()

	svc.handleLearningRequest(rec, req, LearningDispositionSpam)

	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	assert.Equal(t, `Basic realm="smtp-feedback-learning"`, rec.Header().Get("WWW-Authenticate"))
}

func TestReadLearningBodyRejectsTooLargeBody(t *testing.T) {
	svc := &Service{cfg: config.SMTPFeedback{MaxReportBytes: 4}}
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/feedback/learn/spam", bytesReader([]byte("12345")))

	_, err := svc.readLearningBody(req)

	require.ErrorIs(t, err, errLearningTooLarge)
}

func TestClickHouseLearningEvidenceStorePrefersRenderedBeforeAccepted(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	eventID := uuid.New()
	hash := sha256.Sum256([]byte("Subject: learn\r\n\r\nbody\r\n"))
	conn := &recordingClickHouseLearningConn{
		rows: []recordingClickHouseRow{
			{err: sql.ErrNoRows},
			{values: []any{
				tenantID,
				listenerID,
				"MAIL_DIRECTION_OUTBOUND",
				"MAIL_STREAM_TYPE_TRANSACTIONAL",
				eventID,
				"msg_123",
				uuid.Nil(),
			}},
		},
	}
	store := &clickHouseLearningEvidenceStore{conn: conn, database: "corbie"}

	evidence, ok, err := store.FindLearningEvidence(context.Background(), learningEvidenceQuery{
		TenantID: tenantID,
		Hash:     hash,
	})
	require.NoError(t, err)
	require.True(t, ok)

	require.Len(t, conn.calls, 2)
	assert.Equal(t, learningHashRendered, conn.calls[0].hashKind)
	assert.Equal(t, learningHashAccepted, conn.calls[1].hashKind)
	assert.Equal(t, learningHashAccepted, evidence.HashKind)
	assert.Equal(t, listenerID, evidence.ListenerID)
}

func testLearningService(t *testing.T, queries *testLearningQueries, evidence learningEvidenceStore, learner *RspamdLearningBridge) *Service {
	t.Helper()
	return &Service{
		cfg:      config.SMTPFeedback{MaxReportBytes: 1024},
		logger:   slog.New(slog.DiscardHandler),
		queries:  queries,
		evidence: evidence,
		learner:  learner,
	}
}

func bytesReader(value []byte) io.Reader {
	return bytes.NewReader(value)
}

type testLearningQueries struct {
	credentials        []db.ListenerCredential
	learningInserts    []db.InsertFeedbackLearningEventParams
	learningUpdates    []db.UpdateFeedbackLearningEventStatusParams
	reputationState    db.TenantReputationState
	reputationStateErr error
	reputationInserts  []db.InsertTenantReputationEventParams
	reputationDeltas   []db.ApplyTenantReputationDeltaParams
}

func (q *testLearningQueries) ListListenerCredentialsByUsername(_ context.Context, username string) ([]db.ListenerCredential, error) {
	out := make([]db.ListenerCredential, 0, len(q.credentials))
	for _, key := range q.credentials {
		if key.Username == username {
			out = append(out, key)
		}
	}
	return out, nil
}

func (q *testLearningQueries) InsertFeedbackSignal(context.Context, db.InsertFeedbackSignalParams) (db.FeedbackSignal, error) {
	panic("not implemented")
}

func (q *testLearningQueries) InsertFeedbackLearningEvent(_ context.Context, arg db.InsertFeedbackLearningEventParams) (db.FeedbackLearningEvent, error) {
	q.learningInserts = append(q.learningInserts, arg)
	return db.FeedbackLearningEvent{
		EventID:         arg.EventID,
		TenantID:        arg.TenantID,
		ListenerID:      arg.ListenerID,
		Disposition:     arg.Disposition,
		Status:          "accepted",
		MatchedHashKind: arg.MatchedHashKind,
		MatchedHash:     arg.MatchedHash,
		SourceEventID:   arg.SourceEventID,
		MessageRef:      arg.MessageRef,
		TaskID:          arg.TaskID,
		Direction:       arg.Direction,
		StreamType:      arg.StreamType,
	}, nil
}

func (q *testLearningQueries) UpdateFeedbackLearningEventStatus(_ context.Context, arg db.UpdateFeedbackLearningEventStatusParams) (db.FeedbackLearningEvent, error) {
	q.learningUpdates = append(q.learningUpdates, arg)
	return db.FeedbackLearningEvent{
		EventID:   arg.EventID,
		Status:    arg.Status,
		ErrorText: arg.ErrorText,
	}, nil
}

func (q *testLearningQueries) ApplyTenantSuppressionFromFeedback(context.Context, db.ApplyTenantSuppressionFromFeedbackParams) (db.TenantSuppressionList, error) {
	panic("not implemented")
}

func (q *testLearningQueries) ApplyGlobalSuppressionFromFeedback(context.Context, db.ApplyGlobalSuppressionFromFeedbackParams) (db.GlobalSuppressionList, error) {
	panic("not implemented")
}

func (q *testLearningQueries) CountDistinctFeedbackTenantsForRecipient(context.Context, db.CountDistinctFeedbackTenantsForRecipientParams) (int64, error) {
	panic("not implemented")
}

func (q *testLearningQueries) CountSpamComplaintFeedbackForRecipient(context.Context, db.CountSpamComplaintFeedbackForRecipientParams) (int64, error) {
	panic("not implemented")
}

func (q *testLearningQueries) GetFeedbackDeliveryRefByTokenHash(context.Context, []byte) (db.FeedbackDeliveryRef, error) {
	panic("not implemented")
}

func (q *testLearningQueries) GetTenantReputationState(_ context.Context, tenantID uuid.UUID) (db.TenantReputationState, error) {
	if q.reputationStateErr != nil {
		return db.TenantReputationState{}, q.reputationStateErr
	}
	if q.reputationState.TenantID == uuid.Nil() && q.reputationState.Score == 0 {
		return db.TenantReputationState{TenantID: tenantID, Score: 100}, nil
	}
	return q.reputationState, nil
}

func (q *testLearningQueries) InsertTenantReputationEvent(_ context.Context, arg db.InsertTenantReputationEventParams) (db.TenantReputationEvent, error) {
	q.reputationInserts = append(q.reputationInserts, arg)
	return db.TenantReputationEvent{}, nil
}

func (q *testLearningQueries) ApplyTenantReputationDelta(_ context.Context, arg db.ApplyTenantReputationDeltaParams) (db.ApplyTenantReputationDeltaRow, error) {
	q.reputationDeltas = append(q.reputationDeltas, arg)
	return db.ApplyTenantReputationDeltaRow{TenantID: arg.TenantID, Score: 100}, nil
}

func (q *testLearningQueries) CountTenantUnsubscribeFeedbackSince(context.Context, db.CountTenantUnsubscribeFeedbackSinceParams) (int64, error) {
	return 0, nil
}

func (q *testLearningQueries) GetTenantReputationPolicy(context.Context, uuid.UUID) (db.GetTenantReputationPolicyRow, error) {
	policy := defaultReputationPolicy()
	return db.GetTenantReputationPolicyRow{
		ReputationRecoveryTargetScore:        policy.RecoveryTargetScore,
		ReputationSpamComplaintWeight:        policy.SpamComplaintWeight,
		ReputationPolicyViolationWeight:      policy.PolicyViolationWeight,
		ReputationHardBounceWeight:           policy.HardBounceWeight,
		ReputationUnsubscribeWeight:          policy.UnsubscribeWeight,
		ReputationNegativeStreakBonusCap:     int32(policy.NegativeStreakBonusCap),
		ReputationUnsubscribeWindowSeconds:   int64(policy.UnsubscribeWindow / time.Second),
		ReputationUnsubscribeThreshold:       policy.UnsubscribeThreshold,
		ReputationRecoveryQuietPeriodSeconds: int64(policy.RecoveryQuietPeriod / time.Second),
		ReputationRecoverySuccessesPerPoint:  policy.RecoverySuccessesPerPoint,
	}, nil
}

type recordingLearningEvidenceStore struct {
	calls  []learningEvidenceQuery
	result learningEvidence
	found  bool
	err    error
}

func (s *recordingLearningEvidenceStore) FindLearningEvidence(_ context.Context, query learningEvidenceQuery) (learningEvidence, bool, error) {
	s.calls = append(s.calls, query)
	return s.result, s.found, s.err
}

type recordingClickHouseLearningConn struct {
	calls []recordingClickHouseLearningCall
	rows  []recordingClickHouseRow
}

type recordingClickHouseLearningCall struct {
	hashKind string
	hash     string
}

func (c *recordingClickHouseLearningConn) QueryRow(_ context.Context, _ string, args ...any) chdriver.Row {
	c.calls = append(c.calls, recordingClickHouseLearningCall{
		hashKind: args[1].(string),
		hash:     args[2].(string),
	})
	if len(c.rows) == 0 {
		return recordingClickHouseRow{err: errors.New("unexpected query")}
	}
	row := c.rows[0]
	c.rows = c.rows[1:]
	return row
}

func (c *recordingClickHouseLearningConn) Close() error {
	return nil
}

func (c *recordingClickHouseLearningConn) Ping(context.Context) error {
	return nil
}

type recordingClickHouseRow struct {
	values []any
	err    error
}

func (r recordingClickHouseRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i, value := range r.values {
		switch target := dest[i].(type) {
		case *uuid.UUID:
			*target = value.(uuid.UUID)
		case *string:
			*target = value.(string)
		default:
			panic("unsupported scan target")
		}
	}
	return nil
}

func (r recordingClickHouseRow) Err() error {
	return r.err
}

func (r recordingClickHouseRow) ScanStruct(any) error {
	return errors.New("not implemented")
}

func TestHandleLearningRequestLogsServerFailuresWithTheirContext(t *testing.T) {
	cases := map[string]struct {
		learner *RspamdLearningBridge
		status  int
		message string
		level   string
		cause   string
	}{
		"not configured": {
			learner: nil, status: http.StatusServiceUnavailable,
			message: "learning is not configured", level: "WARN", cause: "learning is not configured",
		},
		"rspamd failed": {
			learner: NewRspamdLearningBridge(&recordingRspamdLearner{err: errors.New("rspamd unavailable")}),
			status:  http.StatusBadGateway, message: "rspamd learning failed", level: "ERROR", cause: "rspamd unavailable",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			tenantID, listenerID, eventID := uuid.New(), uuid.New(), uuid.New()
			secret := "learn-secret"
			hash, err := credentials.Hash(secret)
			require.NoError(t, err)
			raw := []byte("Subject: private\r\n\r\nconfidential body\r\n")
			queries := &testLearningQueries{credentials: []db.ListenerCredential{{
				TenantID: tenantID, Username: "crb_tx_demo", SecretHash: hash,
			}}}
			svc := testLearningService(t, queries, &recordingLearningEvidenceStore{
				result: learningEvidence{
					TenantID: tenantID, ListenerID: listenerID, HashKind: learningHashRendered,
					EventID: eventID, MatchedHash: sha256.Sum256(raw),
				},
				found: true,
			}, tc.learner)
			var logs bytes.Buffer
			svc.logger = slog.New(slog.NewTextHandler(&logs, nil))
			req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/v1/feedback/learn/spam", bytesReader(raw))
			req.SetBasicAuth("crb_tx_demo", secret)
			rec := httptest.NewRecorder()

			svc.handleLearningRequest(rec, req, LearningDispositionSpam)

			assert.Equal(t, tc.status, rec.Code)
			var body map[string]string
			require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &body))
			assert.Equal(t, tc.message, body["error"], "the response stays generic")
			out := logs.String()
			assert.Contains(t, out, "level="+tc.level)
			assert.Contains(t, out, tc.cause)
			assert.Contains(t, out, "tenant_id="+tenantID.String())
			assert.Contains(t, out, "listener_id="+listenerID.String())
			assert.Contains(t, out, "evidence_event_id="+eventID.String())
			assert.NotContains(t, out, "confidential body", "message content is never logged")
			assert.NotContains(t, out, secret)
		})
	}
}
