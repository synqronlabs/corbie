// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/synqronlabs/raven/mail"
	"go.opentelemetry.io/otel/attribute"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/actionvalidation"
	mailpolicy "corbie.sh/routing/policy"
	"corbie.sh/routing/recipientsets"
	routingruntime "corbie.sh/routing/runtime"
	db "corbie.sh/store/postgres/gen"
)

var (
	errUnsupportedSubmissionAction = errors.New("unsupported submission action")
	errSubmissionRecipientLimit    = errors.New("submission recipient limit exceeded")
	errScriptRouterUnavailable     = errors.New("routing script runtime is not configured")
)

func validateSubmissionRecipientCount(recipients []string) error {
	if len(recipients) > maxSubmissionRecipients {
		return fmt.Errorf("%w: got %d, maximum %d", errSubmissionRecipientLimit, len(recipients), maxSubmissionRecipients)
	}
	return nil
}

type ruleStore interface {
	GetDomainByName(ctx context.Context, arg db.GetDomainByNameParams) (db.Domain, error)
	ListSubmissionListenerDomainGrants(ctx context.Context, listenerID uuid.UUID) ([]db.ListSubmissionListenerDomainGrantsRow, error)
}

// scriptRouter evaluates a listener's routing script.
type scriptRouter interface {
	Evaluate(ctx context.Context, listener routingruntime.Listener, input routingruntime.Input) (*mailpolicy.Outcome, error)
	TenantSlug(ctx context.Context, tenantID uuid.UUID) (string, error)
}

// routingDecision is the submission's resolved script outcome in the shape the
// terminal-action and task builders consume.
type routingDecision struct {
	TerminalAction        string
	TerminalActionPayload []byte
	UsedListenerDefault   bool
	HeaderOperations      []modifyHeaderOperation
	AdditionalRecipients  []string
	Outcome               *mailpolicy.Outcome
}

// routingMessage is what the routing script sees of the message. The body is
// spooled before routing, so its size and 8-bit content are known.
type routingMessage struct {
	headers     mail.Headers
	ref         string
	headerBytes int64
	bodyBytes   int64
	has8Bit     bool
}

// resolveRoutingDecision runs the listener's routing script once for the
// whole transaction: every accepted recipient after the Bcc merge.
func (s *session) resolveRoutingDecision(ctx context.Context, message routingMessage) (routingDecision, error) {
	ctx, span := s.startSpanFromContext(
		ctx,
		"smtp.submission.resolve_routing",
		attribute.String("corbie.smtp.listener_id", s.listener.ID.String()),
		attribute.Int("corbie.smtp.recipient_count", len(s.to)),
	)
	defer span.End()

	if s.evaluator == nil {
		recordSpanError(span, errScriptRouterUnavailable)
		return routingDecision{}, errScriptRouterUnavailable
	}
	slug, err := s.evaluator.TenantSlug(ctx, s.tenantID)
	if err != nil {
		wrappedErr := fmt.Errorf("load tenant slug for listener %s: %w", s.listener.ID, err)
		recordSpanError(span, wrappedErr)
		return routingDecision{}, wrappedErr
	}
	facts := s.routingFacts(slug, message)
	var sets recipientsets.Source
	if resolver, ok := s.rules.(recipientSetSnapshotResolver); ok {
		sets = recipientsets.NewLazySource(func() (recipientsets.Snapshot, error) {
			return resolver.RecipientSetSnapshot(ctx, s.tenantID)
		})
	}
	outcome, err := s.evaluator.Evaluate(ctx, routingruntime.Listener{ID: s.listener.ID, TenantID: s.tenantID}, routingruntime.Input{Facts: facts, Sets: sets})
	if err != nil {
		wrappedErr := fmt.Errorf("evaluate routing script for listener %s: %w", s.listener.ID, err)
		recordSpanError(span, wrappedErr)
		return routingDecision{}, wrappedErr
	}
	decision, err := resolveScriptOutcome(outcome)
	if err != nil {
		wrappedErr := fmt.Errorf("resolve routing outcome for listener %s: %w", s.listener.ID, err)
		recordSpanError(span, wrappedErr)
		return routingDecision{}, wrappedErr
	}
	span.SetAttributes(decision.traceAttributes()...)
	span.SetAttributes(
		attribute.Int("corbie.smtp.header_operation_count", len(decision.HeaderOperations)),
		attribute.Int("corbie.smtp.additional_recipient_count", len(decision.AdditionalRecipients)),
	)
	return decision, nil
}

// resolveScriptOutcome maps a script outcome onto the terminal-action payloads.
func resolveScriptOutcome(outcome *mailpolicy.Outcome) (routingDecision, error) {
	decision := routingDecision{UsedListenerDefault: outcome.DefaultApplied, Outcome: outcome}
	terminal := outcome.Terminal
	var payload any
	switch terminal.Kind {
	case mailpolicy.KindDeliverShared:
		decision.TerminalAction, payload = actionDeliver, actionvalidation.DeliverPayload{SharedPools: !outcome.DefaultApplied}
	case mailpolicy.KindDeliverDedicated:
		decision.TerminalAction, payload = actionDeliverDedicated, actionvalidation.DeliverDedicatedPayload{PoolID: terminal.PoolID}
	case mailpolicy.KindDeliverSmarthost:
		decision.TerminalAction, payload = actionSmarthostRelay, actionvalidation.SmarthostRelayPayload{RelayRef: terminal.Ref, PoolID: terminal.PoolID}
	case mailpolicy.KindDrop:
		decision.TerminalAction, payload = actionDrop, actionvalidation.DropPayload{AuditReason: terminal.Reason}
	case mailpolicy.KindReject, mailpolicy.KindDefer:
		decision.TerminalAction = actionReject
		if terminal.Kind == mailpolicy.KindDefer {
			decision.TerminalAction = actionDefer
		}
		payload = actionvalidation.RejectPayload{SMTPStatusCode: terminal.Code, EnhancedStatusCode: terminal.Enhanced, Message: terminal.Text, AuditReason: terminal.Reason}
	default:
		return routingDecision{}, fmt.Errorf("%w %q", errUnsupportedSubmissionAction, terminal.Kind)
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return routingDecision{}, fmt.Errorf("encode %s terminal: %w", terminal.Kind, err)
	}
	decision.TerminalActionPayload = encoded
	for _, intent := range outcome.Intents {
		switch intent.Kind {
		case mailpolicy.KindHeaderSet, mailpolicy.KindHeaderAppend, mailpolicy.KindHeaderRemove:
			decision.HeaderOperations = append(decision.HeaderOperations, modifyHeaderOperation{
				Op: strings.TrimPrefix(string(intent.Kind), "header."), Header: intent.Header, Value: intent.Value,
			})
		case mailpolicy.KindRecipientAdd:
			decision.AdditionalRecipients = actionvalidation.MergeRecipients(decision.AdditionalRecipients, []string{intent.Address})
		default:
			return routingDecision{}, fmt.Errorf("%w %q", errUnsupportedSubmissionAction, intent.Kind)
		}
	}
	return decision, nil
}

func (d routingDecision) traceAttributes() []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String("corbie.smtp.routing_terminal_action", d.TerminalAction),
		attribute.Bool("corbie.smtp.routing_used_listener_default", d.UsedListenerDefault),
	}
	if d.Outcome != nil && d.Outcome.RevisionID != uuid.Nil() {
		attrs = append(attrs, attribute.Int64("corbie.smtp.routing_script_revision", int64(d.Outcome.Revision)))
	}
	if d.Outcome != nil && d.Outcome.Fault != nil {
		attrs = append(attrs, attribute.String("corbie.smtp.routing_script_fault", d.Outcome.Fault.Reason))
	}
	return attrs
}

// scriptRevision returns the evaluating revision number, or 0.
func (d routingDecision) scriptRevision() int32 {
	if d.Outcome == nil {
		return 0
	}
	return d.Outcome.Revision
}

// routingFacts builds the fact model for the whole transaction.
func (s *session) routingFacts(slug string, message routingMessage) *mailfacts.Facts {
	return &mailfacts.Facts{
		ListenerID: s.listener.ID, ListenerType: mailfacts.ListenerSubmission, ListenerStream: s.listener.StreamType,
		ListenerDisplayName: s.listener.DisplayName, TenantID: s.tenantID, TenantSlug: slug,
		MessageRef: message.ref, SizeBytes: message.headerBytes + message.bodyBytes, HeaderBytes: message.headerBytes,
		BodyBytes: message.bodyBytes, BodyKnown: true, Has8Bit: message.has8Bit, BodyType: string(s.bodyType),
		MailFrom: s.from, RcptTo: append([]string(nil), s.to...), Headers: message.headers,
		Session: mailfacts.Session{
			RemoteAddr: remoteAddr(s.conn),
			TLSActive:  s.conn != nil && s.conn.TLS() != nil,
			TLSVersion: tlsVersion(s.conn),
			EHLOName:   ehloName(s.conn),
		},
		ReceivedAt: time.Now().UTC(),
	}
}
