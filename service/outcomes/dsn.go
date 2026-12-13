// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package outcomes

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"uuid"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/egresspool"
	"corbie.sh/ledger"
	"corbie.sh/mail/dsn"
	"corbie.sh/store/spool"
)

// MessageAcceptor accepts a generated message with its tasks. *accept.Acceptor implements it.
type MessageAcceptor interface {
	Accept(ctx context.Context, msg accept.Message, tasks []*accept.Task) (accept.Result, error)
}

// MessageReader reads a stored message. *spool.Spool implements it.
type MessageReader interface {
	Get(ctx context.Context, key string, w io.Writer) (spool.Object, error)
}

// DSNReturner returns local DSNs for relayed inbound mail that could not be delivered.
type DSNReturner struct {
	acceptor MessageAcceptor
	messages MessageReader
	// reportingDomain names the reporting MTA, the platform's forwarding domain.
	reportingDomain string
	// scratchDir holds a DSN while it is accepted.
	scratchDir string
}

// NewDSNReturner returns a DSNReturner that accepts DSNs through acceptor, reading the returned
// original from messages.
func NewDSNReturner(acceptor MessageAcceptor, messages MessageReader, reportingDomain, scratchDir string) (*DSNReturner, error) {
	if acceptor == nil || messages == nil || strings.TrimSpace(reportingDomain) == "" || strings.TrimSpace(scratchDir) == "" {
		return nil, errors.New("outcomes: a DSN needs an acceptor, the spool, a reporting domain, and a scratch directory")
	}
	return &DSNReturner{acceptor: acceptor, messages: messages, reportingDomain: reportingDomain, scratchDir: scratchDir}, nil
}

// dsnEligible reports whether an outcome earns a local DSN: a terminal failure of relayed or
// forwarded inbound mail whose sender's authorization allows one.
func dsnEligible(outcome *events.DeliveryOutcome) bool {
	result := outcome.GetResult()
	if result != events.DeliveryResult_DELIVERY_RESULT_FAILED && result != events.DeliveryResult_DELIVERY_RESULT_EXPIRED {
		return false
	}
	if outcome.GetMetadata().GetMailDirection() != events.MailDirection_MAIL_DIRECTION_INBOUND || outcome.GetPayload().GetEnvelope() == nil {
		return false
	}
	failure := outcome.GetInboundFailureContext()
	if failure == nil {
		return false
	}
	action := failure.GetSourceAction()
	if action != events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD && action != events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY {
		return false
	}
	sender := strings.TrimSpace(failure.GetOriginalMailFrom())
	return failure.GetExternalDsnAllowed() &&
		failure.GetAuthorization() != events.InboundDsnAuthorization_INBOUND_DSN_AUTHORIZATION_UNSPECIFIED &&
		sender != "" && sender != "<>"
}

// Return builds the outcome's DSN and accepts it, addressed to the original sender on the system
// pool. Its task ID and dedupe ID derive from the failed task, so a repeated return stores and
// publishes it once.
func (r *DSNReturner) Return(ctx context.Context, outcome *events.DeliveryOutcome) error {
	task, err := dsnTask(outcome)
	if err != nil {
		return err
	}
	raw, err := r.build(ctx, outcome, task.GetMetadata().GetTaskId())
	if err != nil {
		return err
	}
	path, err := r.writeScratch(raw)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(path) }()
	messageID, tenantID := uuid.MustParse(task.GetMetadata().GetTaskId()), uuid.MustParse(task.GetMetadata().GetTenantId())
	_, err = r.acceptor.Accept(ctx, accept.Message{
		TenantID: tenantID, MessageID: messageID, AcceptedAt: occurredAt(outcome), Path: path,
	}, []*accept.Task{{
		Message:  task,
		Channel:  events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		Outbound: &accept.Outbound{StreamType: egresspool.StreamTypeSystem, Recipient: outcome.GetInboundFailureContext().GetOriginalMailFrom()},
		DedupeID: messaging.DedupeMessageID("local_dsn", outcome.GetMetadata().GetTaskId()),
	}})
	if err != nil {
		return fmt.Errorf("accept local DSN: %w", err)
	}
	return nil
}

// build renders the DSN for the outcome's failure, returning as much of the original as fits.
func (r *DSNReturner) build(ctx context.Context, outcome *events.DeliveryOutcome, taskID string) ([]byte, error) {
	original, err := r.original(ctx, outcome.GetPayload().GetSpoolKey())
	if err != nil {
		return nil, err
	}
	envelope := outcome.GetPayload().GetEnvelope()
	recipient := envelope.GetRcptTo()
	if len(recipient) != 1 {
		return nil, errors.New("local DSN source task must have exactly one recipient")
	}
	diagnostic := "delivery failed"
	if code := outcome.GetSmtpStatusCode(); code >= 400 && code <= 599 {
		diagnostic = outcome.GetDiagnostic()
	}
	raw, err := dsn.Build(dsn.Input{
		TaskID:             taskID,
		ReportingDomain:    r.reportingDomain,
		OriginalMailFrom:   outcome.GetInboundFailureContext().GetOriginalMailFrom(),
		FinalRecipient:     recipient[0].GetAddress(),
		OriginalRecipient:  recipient[0].GetDsnOrcpt(),
		OriginalEnvelopeID: envelope.GetDsn().GetEnvid(),
		RemoteMTA:          outcome.GetRemoteHost(),
		SMTPCode:           int(outcome.GetSmtpStatusCode()),
		EnhancedStatusCode: outcome.GetEnhancedStatusCode(),
		Diagnostic:         diagnostic,
		ArrivalDate:        time.Unix(outcome.GetMetadata().GetAcceptedAtUtc(), 0).UTC(),
		AttemptDate:        occurredAt(outcome),
		ReturnFull:         envelope.GetDsn().GetRet() == events.DsnRet_DSN_RET_FULL && envelope.GetBodyType() != events.BodyType_BODY_TYPE_BINARYMIME,
		RequiresSMTPUTF8:   envelope.GetRequiresSmtputf8(),
		OriginalMessage:    original,
	})
	if err != nil {
		return nil, fmt.Errorf("build local DSN: %w", err)
	}
	return raw, nil
}

// original reads the start of the stored message the DSN returns. A message that has already left
// the spool returns nothing, and the DSN carries the failure alone.
func (r *DSNReturner) original(ctx context.Context, key string) ([]byte, error) {
	var head boundedBuffer
	head.limit = dsn.MaxReturnedContentBytes + 1
	if _, err := r.messages.Get(ctx, key, &head); err != nil {
		if errors.Is(err, spool.ErrNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("read the original for a local DSN: %w", err)
	}
	return head.data, nil
}

// writeScratch writes the DSN to a scratch file for the accept path to store.
func (r *DSNReturner) writeScratch(raw []byte) (string, error) {
	file, err := os.CreateTemp(r.scratchDir, ".dsn-*.eml")
	if err != nil {
		return "", fmt.Errorf("create local DSN scratch file: %w", err)
	}
	path := file.Name()
	if _, err := file.Write(raw); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", fmt.Errorf("write local DSN scratch file: %w", err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", fmt.Errorf("close local DSN scratch file: %w", err)
	}
	return path, nil
}

// dsnTask returns the DSN's task: from the null sender to the original sender, on the system
// stream, signed with the platform's DSN identity, and correlated with the failed task.
func dsnTask(outcome *events.DeliveryOutcome) (*events.SmtpEgressTask, error) {
	source := outcome.GetMetadata()
	if _, err := uuid.Parse(source.GetTenantId()); err != nil {
		return nil, fmt.Errorf("parse local DSN tenant id: %w", err)
	}
	if _, err := uuid.Parse(source.GetListenerId()); err != nil {
		return nil, fmt.Errorf("parse local DSN listener id: %w", err)
	}
	if _, err := uuid.Parse(source.GetTaskId()); err != nil {
		return nil, fmt.Errorf("parse local DSN source task id: %w", err)
	}
	sender := outcome.GetInboundFailureContext().GetOriginalMailFrom()
	taskID := ledger.DeterministicTaskID(source.GetTaskId(), "smtp", sender, "local_dsn")
	smtputf8 := outcome.GetPayload().GetEnvelope().GetRequiresSmtputf8()
	bodyType := events.BodyType_BODY_TYPE_7BIT
	if smtputf8 {
		bodyType = events.BodyType_BODY_TYPE_8BITMIME
	}
	at := occurredAt(outcome)
	originatedAt := at.UnixMilli()
	correlation := source.GetTaskId()
	return &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:                 taskID,
			TenantId:               source.GetTenantId(),
			ListenerId:             source.GetListenerId(),
			AcceptedAtUtc:          at.Unix(),
			TaskOriginatedAtUnixMs: &originatedAt,
			RoutingDecision:        &events.RoutingDecision{TerminalAction: events.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN},
			MailDirection:          events.MailDirection_MAIL_DIRECTION_INBOUND,
			MailStreamType:         events.MailStreamType_MAIL_STREAM_TYPE_SYSTEM,
			MessageRef:             source.GetMessageRef(),
			CorrelationTaskId:      &correlation,
		},
		Payload: &events.Payload{Envelope: &events.Envelope{
			MailFrom:         "<>",
			RcptTo:           []*events.Recipient{{Address: sender, DsnNotify: []events.DsnNotify{events.DsnNotify_DSN_NOTIFY_NEVER}}},
			BodyType:         bodyType,
			RequiresSmtputf8: smtputf8,
		}},
		DeliveryTarget: &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_DirectMx{DirectMx: &events.DirectMxDelivery{}}},
		SigningPolicy:  events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PLATFORM_DSN,
	}, nil
}

func occurredAt(outcome *events.DeliveryOutcome) time.Time {
	return time.UnixMilli(outcome.GetOccurredAtUnixMs()).UTC()
}

// boundedBuffer keeps the first limit bytes written to it and discards the rest.
type boundedBuffer struct {
	data  []byte
	limit int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if room := b.limit - len(b.data); room > 0 {
		b.data = append(b.data, p[:min(room, len(p))]...)
	}
	return len(p), nil
}
