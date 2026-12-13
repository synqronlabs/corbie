// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"uuid"

	"github.com/hashicorp/golang-lru/v2/expirable"

	events "corbie.sh/api/proto/gen/corbie/v1"
	mailnotify "corbie.sh/notify"
	routingruntime "corbie.sh/routing/runtime"
)

const (
	// faultEventInterval is the minimum gap between two fault events for one
	// script revision from one process. A broken revision faults on every
	// message, and one sample per interval (with a suppressed count) is enough
	// to explain it without flooding the tenant's stream.
	faultEventInterval = time.Minute
	// faultEventPublishTimeout bounds one fault event publish. The publish runs
	// in the background, detached from the DATA reply and the connection.
	faultEventPublishTimeout = 5 * time.Second
	faultReporterCacheSize   = 4096
)

// faultReporter samples routing-script fault events per script revision.
// It is shared by every session of one Service; its mutex is taken only when
// a script faults, never on the success path.
type faultReporter struct {
	mu        sync.Mutex
	revisions *expirable.LRU[uuid.UUID, faultSample]
}

type faultSample struct {
	lastReport time.Time
	suppressed uint64
}

func newFaultReporter() *faultReporter {
	return &faultReporter{
		// An entry outlives the interval so its suppressed count carries into
		// the next report; an idle revision simply starts over.
		revisions: expirable.NewLRU[uuid.UUID, faultSample](faultReporterCacheSize, nil, 10*faultEventInterval),
	}
}

// admit reports whether a fault of revisionID should be published now, and
// how many faults of the revision were suppressed since its previous report.
// Admission uses up the interval even if the publish later fails: fault
// events are a best-effort sample, so a lost report is not retried and its
// suppressed count is not carried forward.
func (r *faultReporter) admit(revisionID uuid.UUID, now time.Time) (bool, uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	sample, _ := r.revisions.Get(revisionID)
	if !sample.lastReport.IsZero() && now.Sub(sample.lastReport) < faultEventInterval {
		sample.suppressed++
		r.revisions.Add(revisionID, sample)
		return false, 0
	}
	r.revisions.Add(revisionID, faultSample{lastReport: now})
	return true, sample.suppressed
}

// reportScriptFaults publishes a sampled fault event for every recipient
// context whose routing script faulted. It is called when the transaction is
// deferred; the publishes run in the background with their own timeout, so
// the 4xx reply is not delayed and a slow stream cannot hold the connection.
func (s *session) reportScriptFaults(ctx context.Context, contexts []recipientContext, messageRef string, occurredAt time.Time) {
	if s.faultReports == nil || s.notifications.Publisher == nil {
		return
	}
	for _, recipientContext := range contexts {
		outcome := recipientContext.decision.Outcome
		if outcome == nil || outcome.Fault == nil || outcome.RevisionID == uuid.Nil() {
			continue
		}
		admitted, suppressed := s.faultReports.admit(outcome.RevisionID, occurredAt)
		if !admitted {
			continue
		}
		smtpResponse := ""
		if response := recipientContext.decision.SMTPResponse; response != nil {
			smtpResponse = strconv.Itoa(response.Code) + " " + response.EnhancedCode.String() + " " + response.Message
		}
		body, err := mailnotify.BuildFaultPayload(mailnotify.FaultInput{
			TenantID:         recipientContext.recipient.route.TenantID.String(),
			ListenerID:       recipientContext.listener.ID.String(),
			MessageRef:       messageRef,
			MailFrom:         s.mailFrom,
			Recipient:        recipientContext.recipient.address,
			SMTPResponse:     smtpResponse,
			Decision:         routingruntime.RoutingDecisionProto(outcome, events.TerminalActionType_TERMINAL_ACTION_TYPE_UNSPECIFIED),
			SuppressedFaults: suppressed,
			OccurredAt:       occurredAt,
		})
		if err != nil {
			s.logger.WarnContext(ctx, "failed to encode routing script fault notification", "err", err)
			continue
		}
		tenantID, listenerID := recipientContext.recipient.route.TenantID.String(), recipientContext.listener.ID.String()
		publisher, logger := s.notifications.Publisher, s.logger
		go func() {
			publishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), faultEventPublishTimeout)
			defer cancel()
			if err := publisher.Publish(publishCtx, tenantID, listenerID, mailnotify.KindFault, mailnotify.FaultEventID(messageRef, listenerID), body); err != nil {
				logger.LogAttrs(publishCtx, slog.LevelWarn, "failed to publish routing script fault notification",
					slog.String("tenant_id", tenantID), slog.String("listener_id", listenerID), slog.Any("err", err))
			}
		}()
	}
}
