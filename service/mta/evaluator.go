// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"uuid"

	"github.com/jackc/pgx/v5"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel/attribute"

	"corbie.sh/routing/actionvalidation"
	mailpolicy "corbie.sh/routing/policy"
	routingruntime "corbie.sh/routing/runtime"
	db "corbie.sh/store/postgres/gen"
)

const (
	actionSMTPForward = actionvalidation.ActionSMTPForward
	actionRelay       = actionvalidation.ActionRelay
	actionS3Store     = actionvalidation.ActionS3Store
	actionAutoReply   = actionvalidation.ActionAutoReply
	actionDrop        = actionvalidation.ActionDrop
	actionReject      = actionvalidation.ActionReject
	actionDefer       = actionvalidation.ActionDefer
)

var errUnsupportedMTAAction = errors.New("unsupported smtp mta action")

// scriptRouter evaluates a listener's routing script.
type scriptRouter interface {
	Evaluate(ctx context.Context, listener routingruntime.Listener, input routingruntime.Input) (*mailpolicy.Outcome, error)
	TenantSlug(ctx context.Context, tenantID uuid.UUID) (string, error)
}

// routingDecision is one recipient context's resolved script outcome in the
// shape the task builders consume.
type routingDecision struct {
	TerminalAction        string
	TerminalActionPayload []byte
	UsedListenerDefault   bool
	RecipientAddress      string
	SideEffects           []actionInstance
	// HeaderOperations edit every inbound copy this context emits. They never
	// touch a header a passing DKIM signature covers; mailpolicy skipped those.
	HeaderOperations []actionvalidation.ModifyHeaderOperation
	// SMTPResponse is the computed reject or defer response.
	SMTPResponse *ravenserver.SMTPError
	Outcome      *mailpolicy.Outcome
}

type actionInstance struct {
	ActionType       string
	ActionPayload    []byte
	RecipientAddress string
}

type contextOutcome struct {
	disposition  string
	smtpError    *ravenserver.SMTPError
	smtpDelivery *smtpDelivery
	autoReply    bool
}

// resolveScriptOutcome maps a script outcome onto the task builders' decision.
// Resources a non-terminal intent names are re-checked here: a forward
// destination that is no longer verified is skipped and recorded, never
// fatal, so a missing copy cannot lose the message.
func resolveScriptOutcome(ctx context.Context, forwardDestinations smtpForwardDestinationResolver, tenantID uuid.UUID, recipient string, outcome *mailpolicy.Outcome) (routingDecision, error) {
	decision := routingDecision{RecipientAddress: recipient, UsedListenerDefault: outcome.DefaultApplied, Outcome: outcome}
	terminal := outcome.Terminal
	if err := setTerminal(&decision, terminal); err != nil {
		return routingDecision{}, err
	}
	if terminal.Kind == mailpolicy.KindReject || terminal.Kind == mailpolicy.KindDefer {
		return decision, nil
	}

	kept := outcome.Intents[:0:0]
	for _, intent := range outcome.Intents {
		skip, err := addIntent(ctx, forwardDestinations, tenantID, &decision, intent)
		if err != nil {
			return routingDecision{}, err
		}
		if skip != "" {
			outcome.Skip(intent, skip)
			continue
		}
		kept = append(kept, intent)
	}
	outcome.Intents = kept
	return decision, nil
}

// setTerminal sets the decision's terminal action, its payload, and for a reject or defer the
// SMTP response.
func setTerminal(decision *routingDecision, terminal mailpolicy.Intent) error {
	var err error
	switch terminal.Kind {
	case mailpolicy.KindDrop:
		decision.TerminalAction = actionDrop
		decision.TerminalActionPayload, err = json.Marshal(actionvalidation.DropPayload{AuditReason: terminal.Reason})
	case mailpolicy.KindReject, mailpolicy.KindDefer:
		decision.TerminalAction = actionReject
		if terminal.Kind == mailpolicy.KindDefer {
			decision.TerminalAction = actionDefer
		}
		parts := mailpolicy.ParseEnhanced(terminal.Enhanced)
		decision.SMTPResponse = &ravenserver.SMTPError{Code: terminal.Code, EnhancedCode: ravenserver.EnhancedCode{parts[0], parts[1], parts[2]}, Message: terminal.Text}
		decision.TerminalActionPayload, err = json.Marshal(actionvalidation.RejectPayload{
			SMTPStatusCode: terminal.Code, EnhancedStatusCode: terminal.Enhanced, Message: terminal.Text, AuditReason: terminal.Reason,
		})
	case mailpolicy.KindRelaySMTP:
		decision.TerminalAction = actionRelay
		decision.TerminalActionPayload, err = json.Marshal(actionvalidation.SMTPRelayPayload{RelayRef: terminal.Ref, PoolID: terminal.PoolID})
	case mailpolicy.KindReply:
		decision.TerminalAction = actionAutoReply
		decision.TerminalActionPayload, err = json.Marshal(actionvalidation.AutoReplyPayload{TemplateRef: terminal.Template})
	default:
		return fmt.Errorf("%w %q", errUnsupportedMTAAction, terminal.Kind)
	}
	if err != nil {
		return fmt.Errorf("encode %s terminal: %w", terminal.Kind, err)
	}
	return nil
}

// addIntent adds a non-terminal intent to the decision: a header edit, or an archive or forward
// side effect. It returns why a forward is skipped instead, if it is.
func addIntent(ctx context.Context, forwardDestinations smtpForwardDestinationResolver, tenantID uuid.UUID, decision *routingDecision, intent mailpolicy.Intent) (string, error) {
	switch intent.Kind {
	case mailpolicy.KindHeaderSet, mailpolicy.KindHeaderAppend, mailpolicy.KindHeaderRemove:
		decision.HeaderOperations = append(decision.HeaderOperations, actionvalidation.ModifyHeaderOperation{
			Op: strings.TrimPrefix(string(intent.Kind), "header."), Header: intent.Header, Value: intent.Value,
		})
	case mailpolicy.KindArchiveS3:
		payload, err := json.Marshal(actionvalidation.S3StorePayload{StorageRef: intent.Ref, ObjectKey: intent.Key})
		if err != nil {
			return "", fmt.Errorf("encode archive intent: %w", err)
		}
		decision.SideEffects = append(decision.SideEffects, actionInstance{ActionType: actionS3Store, ActionPayload: payload, RecipientAddress: decision.RecipientAddress})
	case mailpolicy.KindForwardSMTP:
		forwardTo, skip, err := resolveForwardDestination(ctx, forwardDestinations, tenantID, intent.Ref)
		if err != nil || skip != "" {
			return skip, err
		}
		payload, err := json.Marshal(actionvalidation.SMTPForwardPayload{DestinationRef: intent.Ref})
		if err != nil {
			return "", fmt.Errorf("encode forward intent: %w", err)
		}
		decision.SideEffects = append(decision.SideEffects, actionInstance{ActionType: actionSMTPForward, ActionPayload: payload, RecipientAddress: forwardTo})
	default:
		return "", fmt.Errorf("%w %q", errUnsupportedMTAAction, intent.Kind)
	}
	return "", nil
}

func resolveForwardDestination(ctx context.Context, destinations smtpForwardDestinationResolver, tenantID uuid.UUID, ref string) (string, string, error) {
	if destinations == nil {
		return "", "", errors.New("SMTP forward destination resolver is not configured")
	}
	destination, err := destinations.GetVerifiedSMTPForwardDestinationByRef(ctx, db.GetVerifiedSMTPForwardDestinationByRefParams{TenantID: tenantID, DestinationRef: ref})
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "forward destination is not verified", nil
	}
	if err != nil {
		return "", "", fmt.Errorf("resolve forward destination %q: %w", ref, err)
	}
	forwardTo, err := actionvalidation.ValidateMailbox(destination.EmailAddress, "email_address")
	if err != nil {
		return "", "forward destination address is invalid", nil
	}
	return forwardTo, "", nil
}

func (d routingDecision) traceAttributes() []attribute.KeyValue {
	attrs := []attribute.KeyValue{
		attribute.String("corbie.smtp.routing_terminal_action", d.TerminalAction),
		attribute.Bool("corbie.smtp.routing_used_listener_default", d.UsedListenerDefault),
		attribute.Int("corbie.smtp.routing_side_effect_count", len(d.SideEffects)),
	}
	if d.Outcome != nil && d.Outcome.RevisionID != uuid.Nil() {
		attrs = append(attrs, attribute.Int64("corbie.smtp.routing_script_revision", int64(d.Outcome.Revision)))
	}
	return attrs
}

func (d routingDecision) scriptRevisionID() uuid.UUID {
	if d.Outcome == nil {
		return uuid.Nil()
	}
	return d.Outcome.RevisionID
}

func (d routingDecision) outcome(contextCount int) (contextOutcome, error) {
	switch d.TerminalAction {
	case actionDrop:
		return contextOutcome{disposition: "dropped"}, nil
	case actionReject:
		if d.SMTPResponse == nil {
			return contextOutcome{}, errors.New("reject decision has no SMTP response")
		}
		if contextCount == 1 {
			return contextOutcome{disposition: "rejected", smtpError: d.SMTPResponse}, nil
		}
		return contextOutcome{disposition: "suppressed"}, nil
	case actionRelay:
		delivery, err := resolveSMTPDelivery(d)
		if err != nil {
			return contextOutcome{}, err
		}
		return contextOutcome{disposition: "queued", smtpDelivery: delivery}, nil
	case actionAutoReply:
		return contextOutcome{disposition: "queued", autoReply: true}, nil
	default:
		return contextOutcome{}, fmt.Errorf("%w %q", errUnsupportedMTAAction, d.TerminalAction)
	}
}
