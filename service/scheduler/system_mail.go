// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/systemmail"
)

// The system mail queue's timing.
//
// The lease is longer than the send deadline, and the worker renews the lease
// immediately before sending, so a send that could outlive its lease is the one
// way a second worker could reclaim the job mid-flight and deliver it twice.
const (
	systemMailPollInterval = time.Second
	systemMailLease        = 2 * time.Minute
	systemMailSendDeadline = systemMailLease - 30*time.Second
	// systemMailMaxAttempts is the ceiling a job may set, so no producer can
	// pin a row forever.
	systemMailMaxAttempts = 10
)

// systemMailKind describes how one kind's stored payload becomes a message.
//
// The payload holds the kind's template data, not a rendered body, so a template
// change applies to work that is already queued and a renderer fix does not need
// a data migration.
type systemMailKind struct {
	// actionToken requests a single-use token per attempt, and tokenExpiry says
	// when that token dies. It is nil for a kind whose link carries none.
	actionToken bool
	tokenExpiry func(job db.SystemMailJob, now time.Time) (time.Time, error)
	// render decodes the stored payload and renders the message. token is empty
	// unless actionToken is set.
	render func(s *Service, job db.SystemMailJob, token string) (systemmail.Message, error)
}

// startSystemMailWorker runs the queue when the platform can send mail. A
// disabled platform mail, or no transport, leaves queued jobs queued rather than
// dropping them, which is what an environment that does not send should do.
func (s *Service) startSystemMailWorker(ctx context.Context, wg *sync.WaitGroup) {
	if !s.platformMail.Enabled || s.platformMail.Transport == nil {
		return
	}
	wg.Go(func() {
		s.runSystemMailQueue(ctx)
	})
}

// runSystemMailQueue drains the queue until it is empty and then waits for the
// next poll, so a burst of notices is not paced at one message per tick.
func (s *Service) runSystemMailQueue(ctx context.Context) {
	ticker := time.NewTicker(systemMailPollInterval)
	defer ticker.Stop()
	for {
		for s.processNextSystemMailJob(ctx) && ctx.Err() == nil {
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// processNextSystemMailJob claims and sends at most one message, and reports
// whether it found work.
//
// The claim deliberately has no tenant-status predicate: the notices that matter
// most report a suspension, and a queue that skipped suspended tenants could
// never deliver them.
func (s *Service) processNextSystemMailJob(ctx context.Context) bool {
	job, err := s.queries.ClaimNextSystemMailJob(ctx, pgtype.Timestamptz{Time: time.Now().UTC().Add(-systemMailLease), Valid: true})
	if errors.Is(err, pgx.ErrNoRows) {
		return false
	}
	if err != nil {
		s.logger.ErrorContext(ctx, "claim system mail job", "err", err)
		return false
	}

	kind, ok := systemMailKinds[systemmail.Kind(job.Kind)]
	if !ok {
		s.failSystemMailJob(ctx, job, "unsupported_kind", fmt.Errorf("no renderer is registered for system mail kind %q", job.Kind))
		return true
	}

	token := ""
	if kind.actionToken {
		if token, ok = s.mintSystemMailToken(ctx, job, kind); !ok {
			return true
		}
	}

	message, renderErr := kind.render(s, job, token)
	if renderErr != nil {
		// A render failure is a defect rather than a delivery problem, so it still
		// goes through the retry budget before it is recorded as terminal.
		s.retrySystemMailJob(ctx, job, "render", renderErr)
		return true
	}

	s.deliverSystemMailJob(ctx, job, message)
	return true
}

// mintSystemMailToken mints a kind's single-use token and stores only its hash on
// the job. It reports false when the job must not be sent, having already
// recorded the reason.
func (s *Service) mintSystemMailToken(ctx context.Context, job db.SystemMailJob, kind systemMailKind) (string, bool) {
	// The token's prefix is the invite's, which is the only kind whose link
	// carries one today; a forwarding link has no prefix and its reader hashes
	// the whole value.
	prefix := identity.PrefixInvite
	if systemmail.Kind(job.Kind) == systemmail.KindForwardingDestinationVerification {
		prefix = ""
	}
	expires, err := kind.tokenExpiry(job, time.Now().UTC())
	if err != nil {
		s.failSystemMailJob(ctx, job, "token_expired", err)
		return "", false
	}
	token, hash, err := identity.NewToken(prefix)
	if err != nil {
		s.retrySystemMailJob(ctx, job, "token_generation", err)
		return "", false
	}
	if _, err := s.queries.SetSystemMailJobToken(ctx, db.SetSystemMailJobTokenParams{
		TokenHash:      hash,
		TokenExpiresAt: pgtype.Timestamptz{Time: expires, Valid: true},
		ID:             job.ID,
		AttemptCount:   job.AttemptCount,
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.logger.WarnContext(ctx, "lost system mail job lease before send", "job_id", job.ID, "kind", job.Kind, "attempt_count", job.AttemptCount)
			return "", false
		}
		// A store failure leaves the job in "sending"; at the attempt limit it
		// would never be claimed again, so it is handed to the retry path rather
		// than dropped.
		s.retrySystemMailJob(ctx, job, "token_store", err)
		return "", false
	}
	return token, true
}

// deliverSystemMailJob re-proves ownership, renews the lease, and delivers, then
// records the outcome. A worker that lost the job to a reclaim must not deliver
// it.
func (s *Service) deliverSystemMailJob(ctx context.Context, job db.SystemMailJob, message systemmail.Message) {
	if _, err := s.queries.RenewSystemMailJobLease(ctx, db.RenewSystemMailJobLeaseParams{ID: job.ID, AttemptCount: job.AttemptCount}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			s.logger.WarnContext(ctx, "lost system mail job lease before delivery", "job_id", job.ID, "kind", job.Kind, "attempt_count", job.AttemptCount)
			return
		}
		s.retrySystemMailJob(ctx, job, "lease_renewal", err)
		return
	}

	sendCtx, cancel := context.WithTimeout(ctx, systemMailSendDeadline)
	sendErr := s.platformMail.Transport.Deliver(sendCtx, systemmail.Delivery{
		JobID:     job.ID.String(),
		Kind:      job.Kind,
		Recipient: job.Recipient,
		Subject:   message.Subject,
		HTML:      message.HTML,
		Text:      message.Text,
	})
	cancel()
	if sendErr != nil {
		s.retrySystemMailJob(ctx, job, systemmail.ErrorCategory(sendErr), sendErr)
		return
	}
	if _, err := s.queries.CompleteSystemMailJob(ctx, db.CompleteSystemMailJobParams{ID: job.ID, AttemptCount: job.AttemptCount}); err != nil {
		s.logger.ErrorContext(ctx, "complete system mail job", "job_id", job.ID, "kind", job.Kind, "err", err)
		return
	}
	s.logger.InfoContext(ctx, "system mail accepted", "job_id", job.ID, "kind", job.Kind, "tenant_id", systemMailTenantID(job), "attempt_count", job.AttemptCount)
}

func (s *Service) retrySystemMailJob(ctx context.Context, job db.SystemMailJob, category string, cause error) {
	category = truncateSystemMailCategory(category)
	if job.AttemptCount >= systemMailMaxAttempts || job.AttemptCount >= job.MaxAttempts || !systemmail.Retryable(cause) {
		s.failSystemMailJob(ctx, job, category, cause)
		return
	}
	nextAttempt := time.Now().UTC().Add(systemMailRetryDelay(job.AttemptCount, job.ID))
	if _, err := s.queries.RetrySystemMailJob(ctx, db.RetrySystemMailJobParams{
		AvailableAt:       nextAttempt,
		LastErrorCategory: &category,
		ID:                job.ID,
		AttemptCount:      job.AttemptCount,
	}); err != nil {
		s.logger.ErrorContext(ctx, "reschedule system mail job", "job_id", job.ID, "kind", job.Kind, "err", err)
		return
	}
	s.logger.WarnContext(ctx, "system mail delivery deferred", "job_id", job.ID, "kind", job.Kind, "attempt_count", job.AttemptCount, "error_category", category, "retry_at", nextAttempt, "err", cause)
}

func (s *Service) failSystemMailJob(ctx context.Context, job db.SystemMailJob, category string, cause error) {
	category = truncateSystemMailCategory(category)
	if _, err := s.queries.FailSystemMailJob(ctx, db.FailSystemMailJobParams{
		LastErrorCategory: &category,
		ID:                job.ID,
		AttemptCount:      job.AttemptCount,
	}); err != nil {
		s.logger.ErrorContext(ctx, "fail system mail job", "job_id", job.ID, "kind", job.Kind, "err", err)
		return
	}
	s.logger.ErrorContext(ctx, "system mail delivery failed", "job_id", job.ID, "kind", job.Kind, "tenant_id", systemMailTenantID(job), "attempt_count", job.AttemptCount, "error_category", category, "operator_action_required", true, "err", cause)
	if job.Kind == string(systemmail.KindForwardingDestinationVerification) {
		if noticeErr := s.enqueueForwardingVerificationFailedNotice(ctx, job); noticeErr != nil {
			s.logger.ErrorContext(ctx, "queue forwarding verification failure notice", "job_id", job.ID, "operator_action_required", true, "err", noticeErr)
		}
	}
}

// enqueueForwardingVerificationFailedNotice tells the workspace owners that a
// destination could not be confirmed. The address owner never replied, so the
// owners are the only people who can correct it.
func (s *Service) enqueueForwardingVerificationFailedNotice(ctx context.Context, job db.SystemMailJob) error {
	if job.TenantID == nil {
		return nil
	}
	owners, err := s.queries.ListActiveWorkspaceOwnerEmails(ctx, *job.TenantID)
	if err != nil {
		return fmt.Errorf("load workspace owners for verification failure: %w", err)
	}
	var payload systemmail.ForwardingVerificationPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return fmt.Errorf("decode forwarding verification payload for failure notice: %w", err)
	}
	noticePayload, err := json.Marshal(systemmail.ForwardingVerificationFailedPayload{
		EmailAddress: payload.EmailAddress,
		Reference:    payload.Reference,
		Attempts:     fmt.Sprintf("%d", job.AttemptCount),
	})
	if err != nil {
		return fmt.Errorf("encode forwarding verification failure payload: %w", err)
	}
	resourceType, resourceID := "smtp_forward_destination", ""
	if job.ResourceID != nil {
		resourceID = *job.ResourceID
	}
	for _, owner := range owners {
		dedupeKey := "forwarding_destination_verification_failed:" + job.ID.String() + ":" + owner.Email
		if _, err := s.queries.EnqueueSystemMailJob(ctx, db.EnqueueSystemMailJobParams{
			Kind:         string(systemmail.KindForwardingDestinationVerificationFailed),
			DedupeKey:    dedupeKey,
			TenantID:     job.TenantID,
			TenantSlug:   job.TenantSlug,
			Recipient:    owner.Email,
			Payload:      noticePayload,
			ResourceType: &resourceType,
			ResourceID:   &resourceID,
			MaxAttempts:  systemMailMaxAttempts,
		}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("enqueue forwarding verification failure notice: %w", err)
		}
	}
	return nil
}

func truncateSystemMailCategory(category string) string {
	category = strings.TrimSpace(category)
	if category == "" {
		return "internal"
	}
	if len(category) > 64 {
		return category[:64]
	}
	return category
}

func systemMailTenantID(job db.SystemMailJob) string {
	if job.TenantID == nil {
		return ""
	}
	return job.TenantID.String()
}

// systemMailRetryDelay spaces attempts by a capped exponential backoff with a
// per-job jitter, so a submission outage does not release every queued message
// at the same instant.
func systemMailRetryDelay(attempt int32, id uuid.UUID) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	exponent := min(attempt-1, 8)
	base := min(time.Minute*time.Duration(int64(1)<<exponent), time.Hour)
	jitter := time.Duration(id[0]) * base / (4 * 255)
	return base + jitter
}
