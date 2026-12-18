// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedback

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"uuid"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/credentials"
	mailledger "corbie.sh/ledger"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

const (
	learningHashRendered = "rendered_eml_sha256"
	learningHashAccepted = "accepted_eml_sha256"
)

var (
	errLearningUnauthorized   = errors.New("learning request is unauthorized")
	errLearningAmbiguousAuth  = errors.New("learning credentials are ambiguous")
	errLearningEmptyBody      = errors.New("learning raw MIME must not be empty")
	errLearningTooLarge       = errors.New("learning raw MIME exceeds max_report_bytes")
	errLearningEvidenceMiss   = errors.New("learning evidence was not found")
	errLearningNotConfigured  = errors.New("learning is not configured")
	errLearningBadDisposition = errors.New("learning disposition must be spam or ham")
	errLearningRspamd         = errors.New("rspamd learning failed")
)

// learningError is a learning request that failed after it was authenticated: the error, with
// the workspace and, once matched, the evidence it was for, so the boundary that answers it can
// log them. None of its fields carry message content.
type learningError struct {
	err      error
	tenantID uuid.UUID
	evidence *learningEvidence
}

// Error implements the error interface.
func (f *learningError) Error() string { return f.err.Error() }

// Unwrap returns the cause the response mapping matches.
func (f *learningError) Unwrap() error { return f.err }

// logAttrs are the identifiers the failure carries, as log fields.
func (f *learningError) logAttrs() []any {
	attrs := []any{"tenant_id", f.tenantID}
	if f.evidence == nil {
		return attrs
	}
	attrs = append(attrs, "listener_id", f.evidence.ListenerID, "evidence_event_id", f.evidence.EventID,
		"matched_hash_kind", f.evidence.HashKind)
	if f.evidence.TaskID != uuid.Nil() {
		attrs = append(attrs, "task_id", f.evidence.TaskID)
	}
	return attrs
}

type learningAuthResult struct {
	TenantID uuid.UUID
}

type learningResponse struct {
	Disposition     LearningDisposition
	TenantID        uuid.UUID
	ListenerID      uuid.UUID
	MatchedHashKind string
}

func (s *Service) handleLearnSpam(w http.ResponseWriter, r *http.Request) {
	s.handleLearningRequest(w, r, LearningDispositionSpam)
}

func (s *Service) handleLearnHam(w http.ResponseWriter, r *http.Request) {
	s.handleLearningRequest(w, r, LearningDispositionHam)
}

func (s *Service) handleLearningRequest(w http.ResponseWriter, r *http.Request, disposition LearningDisposition) {
	startedAt := time.Now()
	resp, err := s.processLearningRequest(r.Context(), r, disposition)
	s.recordLearningRequest(r.Context(), err, time.Since(startedAt))
	if err != nil {
		s.writeLearningError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, fmt.Sprintf(
		`{"status":"learned","disposition":%q,"tenant_id":%q,"listener_id":%q,"matched_hash_kind":%q}`,
		resp.Disposition,
		resp.TenantID.String(),
		resp.ListenerID.String(),
		resp.MatchedHashKind,
	))
}

func (s *Service) processLearningRequest(ctx context.Context, r *http.Request, disposition LearningDisposition) (learningResponse, error) {
	if _, err := learningAction(disposition); err != nil {
		return learningResponse{}, errLearningBadDisposition
	}
	release, err := s.acquireLearningRequest()
	if err != nil {
		return learningResponse{}, err
	}
	defer release()
	if !s.allowLearningPreAuth(r) {
		return learningResponse{}, errLearningRateLimited
	}
	auth, err := s.authenticateLearningRequest(ctx, r)
	if err != nil {
		return learningResponse{}, err
	}
	if !s.allowLearningTenant(auth.TenantID) {
		return learningResponse{}, errLearningRateLimited
	}
	raw, err := s.readLearningBody(r)
	if err != nil {
		return learningResponse{}, err
	}
	hash := sha256.Sum256(raw)
	evidence, ok, err := s.findLearningEvidence(ctx, auth.TenantID, hash)
	if err != nil {
		return learningResponse{}, &learningError{err: err, tenantID: auth.TenantID}
	}
	if !ok {
		logger := telemetry.LoggerWithTrace(s.logger, ctx)
		logger.WarnContext(ctx, "tenant learning evidence not found", "tenant_id", auth.TenantID, "hash_sha256", hex.EncodeToString(hash[:]))
		return learningResponse{}, errLearningEvidenceMiss
	}
	resp, err := s.learn(ctx, disposition, auth.TenantID, raw, evidence)
	if err != nil {
		return learningResponse{}, &learningError{err: err, tenantID: auth.TenantID, evidence: &evidence}
	}
	return resp, nil
}

// learn records the audit row for matched evidence and trains Rspamd on raw, once per audit row.
func (s *Service) learn(ctx context.Context, disposition LearningDisposition, tenantID uuid.UUID, raw []byte, evidence learningEvidence) (learningResponse, error) {
	resp := learningResponse{
		Disposition:     disposition,
		TenantID:        tenantID,
		ListenerID:      evidence.ListenerID,
		MatchedHashKind: evidence.HashKind,
	}
	auditRow, err := s.insertLearningAudit(ctx, disposition, evidence)
	if err != nil {
		return learningResponse{}, err
	}
	if auditRow.Status == "learned" {
		return resp, nil
	}
	if s.learner == nil {
		s.markLearningAuditFailed(ctx, auditRow.EventID, errLearningNotConfigured)
		return learningResponse{}, errLearningNotConfigured
	}
	if err := s.learner.Learn(ctx, LearningInput{
		TenantID:    tenantID,
		ListenerID:  evidence.ListenerID,
		Disposition: disposition,
		RawMIME:     raw,
	}); err != nil {
		s.markLearningAuditFailed(ctx, auditRow.EventID, err)
		return learningResponse{}, fmt.Errorf("%w: %w", errLearningRspamd, err)
	}
	if err := s.markLearningAuditLearned(ctx, auditRow.EventID); err != nil {
		return learningResponse{}, err
	}
	s.publishLearningLedger(ctx, disposition, evidence)
	return resp, nil
}

func (s *Service) acquireLearningRequest() (func(), error) {
	if s == nil || s.learningLimiter == nil {
		return func() {}, nil
	}
	return s.learningLimiter.acquire()
}

func (s *Service) allowLearningPreAuth(r *http.Request) bool {
	if s == nil || s.learningLimiter == nil {
		return true
	}
	username := ""
	if r != nil {
		username, _, _ = r.BasicAuth()
	}
	return s.learningLimiter.allowPreAuth(username)
}

func (s *Service) allowLearningTenant(tenantID uuid.UUID) bool {
	if s == nil || s.learningLimiter == nil {
		return true
	}
	return s.learningLimiter.allowTenant(tenantID)
}

func (s *Service) authenticateLearningRequest(ctx context.Context, r *http.Request) (learningAuthResult, error) {
	if r == nil {
		return learningAuthResult{}, errLearningUnauthorized
	}
	username, password, ok := r.BasicAuth()
	username = strings.TrimSpace(username)
	if !ok || username == "" || password == "" {
		return learningAuthResult{}, errLearningUnauthorized
	}
	candidates, err := s.queries.ListListenerCredentialsByUsername(ctx, username)
	if err != nil {
		return learningAuthResult{}, fmt.Errorf("list learning listener credentials: %w", err)
	}

	matches := make([]db.ListenerCredential, 0, 1)
	var verifyErr error
	for _, candidate := range candidates {
		ok, err := credentials.Verify(password, candidate.SecretHash)
		if err != nil {
			verifyErr = err
			continue
		}
		if ok {
			matches = append(matches, candidate)
		}
	}
	switch len(matches) {
	case 0:
		if verifyErr != nil && len(candidates) > 0 {
			return learningAuthResult{}, fmt.Errorf("verify learning listener credential: %w", verifyErr)
		}
		return learningAuthResult{}, errLearningUnauthorized
	case 1:
		return learningAuthResult{TenantID: matches[0].TenantID}, nil
	default:
		return learningAuthResult{}, errLearningAmbiguousAuth
	}
}

func (s *Service) readLearningBody(r *http.Request) ([]byte, error) {
	if r == nil || r.Body == nil {
		return nil, errLearningEmptyBody
	}
	maxBytes := s.cfg.MaxReportBytes
	if maxBytes <= 0 {
		maxBytes = config.DefaultSMTPFeedbackMaxReportBytes
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read learning raw MIME: %w", err)
	}
	if int64(len(body)) > maxBytes {
		return nil, errLearningTooLarge
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errLearningEmptyBody
	}
	return body, nil
}

func (s *Service) findLearningEvidence(ctx context.Context, tenantID uuid.UUID, hash [32]byte) (learningEvidence, bool, error) {
	if s.evidence == nil {
		return learningEvidence{}, false, errLearningNotConfigured
	}
	return s.evidence.FindLearningEvidence(ctx, learningEvidenceQuery{
		TenantID: tenantID,
		Hash:     hash,
	})
}

func (s *Service) publishLearningLedger(ctx context.Context, disposition LearningDisposition, evidence learningEvidence) {
	event := &events.MailEvent{
		EventId:            learningEventID(disposition, evidence).String(),
		OccurredAtUnixMs:   time.Now().UTC().UnixMilli(),
		SchemaVersion:      mailledger.SchemaVersion,
		EventType:          events.MailEventType_MAIL_EVENT_TYPE_FEEDBACK_TENANT_TRAINING_RECEIVED,
		SourceService:      sourceService,
		TenantId:           evidence.TenantID.String(),
		ListenerId:         evidence.ListenerID.String(),
		Direction:          learningLedgerDirection(evidence.Direction),
		StreamType:         learningLedgerStreamType(evidence.StreamType),
		MessageRef:         evidence.MessageRef,
		TaskId:             uuidString(pgUUID(evidence.TaskID)),
		FeedbackSignalType: string(disposition),
	}
	if event.GetDirection() == events.MailDirection_MAIL_DIRECTION_UNSPECIFIED || event.GetStreamType() == events.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED {
		s.logger.Warn("skipping tenant training ledger publish because matched evidence lacks direction or stream type", "event_id", evidence.EventID, "direction", evidence.Direction, "stream_type", evidence.StreamType)
		return
	}
	s.publishLedger(ctx, event)
}

func (s *Service) insertLearningAudit(ctx context.Context, disposition LearningDisposition, evidence learningEvidence) (db.FeedbackLearningEvent, error) {
	if s == nil || s.queries == nil {
		return db.FeedbackLearningEvent{}, fmt.Errorf("learning audit store is not configured")
	}
	row, err := s.queries.InsertFeedbackLearningEvent(ctx, db.InsertFeedbackLearningEventParams{
		EventID:         learningEventID(disposition, evidence),
		TenantID:        evidence.TenantID,
		ListenerID:      pgUUID(evidence.ListenerID),
		Disposition:     string(disposition),
		MatchedHashKind: evidence.HashKind,
		MatchedHash:     append([]byte(nil), evidence.MatchedHash[:]...),
		SourceEventID:   pgUUID(evidence.EventID),
		MessageRef:      optionalString(evidence.MessageRef),
		TaskID:          pgUUID(evidence.TaskID),
		Direction:       optionalString(evidence.Direction),
		StreamType:      optionalString(evidence.StreamType),
	})
	if err != nil {
		return db.FeedbackLearningEvent{}, fmt.Errorf("insert learning audit event: %w", err)
	}
	return row, nil
}

func (s *Service) markLearningAuditLearned(ctx context.Context, eventID uuid.UUID) error {
	if s == nil || s.queries == nil {
		return fmt.Errorf("learning audit store is not configured")
	}
	if _, err := s.queries.UpdateFeedbackLearningEventStatus(ctx, db.UpdateFeedbackLearningEventStatusParams{
		EventID: eventID,
		Status:  "learned",
	}); err != nil {
		return fmt.Errorf("mark learning audit learned: %w", err)
	}
	return nil
}

func (s *Service) markLearningAuditFailed(ctx context.Context, eventID uuid.UUID, cause error) {
	if s == nil || s.queries == nil {
		return
	}
	if _, err := s.queries.UpdateFeedbackLearningEventStatus(ctx, db.UpdateFeedbackLearningEventStatusParams{
		EventID:   eventID,
		Status:    "failed",
		ErrorText: learningAuditErrorText(cause),
	}); err != nil {
		s.logger.Warn("failed to mark learning audit failed", "event_id", eventID, "err", err)
	}
}

func learningEventID(disposition LearningDisposition, evidence learningEvidence) uuid.UUID {
	return deterministicUUID("tenant-training", evidence.TenantID.String(), evidence.ListenerID.String(), string(disposition), evidence.EventID.String(), hex.EncodeToString(evidence.MatchedHash[:]))
}

func learningAuditErrorText(err error) *string {
	if err == nil {
		return nil
	}
	value := strings.TrimSpace(err.Error())
	if value == "" {
		return nil
	}
	if len(value) > 2048 {
		value = value[:2048]
	}
	return &value
}

func learningLedgerDirection(value string) events.MailDirection {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "mail_direction_outbound", "outbound":
		return events.MailDirection_MAIL_DIRECTION_OUTBOUND
	case "mail_direction_inbound", "inbound":
		return events.MailDirection_MAIL_DIRECTION_INBOUND
	default:
		return events.MailDirection_MAIL_DIRECTION_UNSPECIFIED
	}
}

func learningLedgerStreamType(value string) events.MailStreamType {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "mail_stream_type_transactional", "transactional":
		return events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL
	case "mail_stream_type_marketing", "marketing":
		return events.MailStreamType_MAIL_STREAM_TYPE_MARKETING
	case "mail_stream_type_system", "system":
		return events.MailStreamType_MAIL_STREAM_TYPE_SYSTEM
	default:
		return events.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED
	}
}

func (s *Service) writeLearningError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, errLearningUnauthorized), errors.Is(err, errLearningAmbiguousAuth):
		w.Header().Set("WWW-Authenticate", `Basic realm="smtp-feedback-learning"`)
		writeError(w, http.StatusUnauthorized, "unauthorized")
	case errors.Is(err, errLearningEmptyBody), errors.Is(err, errLearningBadDisposition):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, errLearningTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "raw MIME exceeds max_report_bytes")
	case errors.Is(err, errLearningRateLimited), errors.Is(err, errLearningConcurrencyLimited):
		writeError(w, http.StatusTooManyRequests, "learning rate limit exceeded")
	case errors.Is(err, errLearningEvidenceMiss):
		writeErrorWithTraceID(w, r, http.StatusNotFound, "message evidence not found")
	case errors.Is(err, errLearningNotConfigured):
		s.logLearningFailure(r.Context(), slog.LevelWarn, "tenant learning is not configured", err)
		writeError(w, http.StatusServiceUnavailable, "learning is not configured")
	case errors.Is(err, errLearningRspamd):
		s.logLearningFailure(r.Context(), slog.LevelError, "tenant learning failed in rspamd", err)
		writeError(w, http.StatusBadGateway, "rspamd learning failed")
	default:
		s.logLearningFailure(r.Context(), slog.LevelError, "tenant learning failed", err)
		writeError(w, http.StatusInternalServerError, "tenant learning failed")
	}
}

// logLearningFailure logs a learning request the service could not complete, with the request's
// trace and the workspace and evidence the request was for, when they are known.
func (s *Service) logLearningFailure(ctx context.Context, level slog.Level, msg string, err error) {
	attrs := []any{"err", err}
	var failure *learningError
	if errors.As(err, &failure) {
		attrs = append(attrs, failure.logAttrs()...)
	}
	telemetry.LoggerWithTrace(s.logger, ctx).Log(ctx, level, msg, attrs...)
}

// recordLearningRequest counts one learning attempt by terminal outcome. An
// evidence miss is otherwise invisible: the request is answered with a 404 and no
// error is returned to a higher layer.
func (s *Service) recordLearningRequest(ctx context.Context, err error, elapsed time.Duration) {
	if s == nil {
		return
	}
	outcome := "learned"
	switch {
	case err == nil:
	case errors.Is(err, errLearningEvidenceMiss):
		outcome = "evidence_missing"
	case errors.Is(err, errLearningUnauthorized), errors.Is(err, errLearningAmbiguousAuth):
		outcome = "unauthorized"
	case errors.Is(err, errLearningEmptyBody), errors.Is(err, errLearningBadDisposition):
		outcome = "invalid_request"
	case errors.Is(err, errLearningTooLarge):
		outcome = "too_large"
	case errors.Is(err, errLearningRateLimited), errors.Is(err, errLearningConcurrencyLimited):
		outcome = "rate_limited"
	case errors.Is(err, errLearningNotConfigured):
		outcome = "not_configured"
	default:
		outcome = "failed"
	}
	s.metrics.RecordOperation(ctx, "tenant_learning", outcome, elapsed)
}
