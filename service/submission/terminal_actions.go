// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"fmt"
	"strings"

	"uuid"

	ravenserver "github.com/synqronlabs/raven/server"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/routing/actionvalidation"
	mailpolicy "corbie.sh/routing/policy"
)

const (
	actionDeliverDedicated          = actionvalidation.ActionDeliverDedicated
	actionDeliver                   = actionvalidation.ActionDeliver
	actionSmarthostRelay            = actionvalidation.ActionSmarthostRelay
	actionDrop                      = actionvalidation.ActionDrop
	actionReject                    = actionvalidation.ActionReject
	actionDefer                     = actionvalidation.ActionDefer
	defaultRejectSMTPStatusCode     = actionvalidation.DefaultRejectSMTPStatusCode
	defaultRejectEnhancedStatusCode = actionvalidation.DefaultRejectEnhancedStatusCode
	defaultRejectMessage            = actionvalidation.DefaultRejectMessage
)

type terminalActionResult struct {
	disposition  string
	auditReason  string
	smtpError    *ravenserver.SMTPError
	smtpDelivery *smtpDelivery
}

type smtpDelivery struct {
	terminalActionType events.TerminalActionType
	poolID             string
	relayRef           string
	// sharedPools asks accept for a shared pool past the workspace's leases.
	sharedPools bool
}

type modifyHeaderOperation = actionvalidation.ModifyHeaderOperation

func resolveTerminalAction(decision routingDecision) (terminalActionResult, error) {
	payload := decision.TerminalActionPayload
	switch decision.TerminalAction {
	case actionDeliver:
		return resolveDeliver(payload)
	case actionDeliverDedicated:
		return resolveDeliverDedicated(payload)
	case actionSmarthostRelay:
		return resolveSmarthostRelay(payload)
	case actionDrop:
		return resolveDrop(payload)
	case actionReject:
		return resolveReject(payload)
	case actionDefer:
		return resolveDefer(payload)
	default:
		return terminalActionResult{}, fmt.Errorf("unsupported submission terminal action %q", decision.TerminalAction)
	}
}

func resolveDeliver(raw []byte) (terminalActionResult, error) {
	payload, err := actionvalidation.DecodePayload[actionvalidation.DeliverPayload](actionDeliver, raw)
	if err != nil {
		return terminalActionResult{}, fmt.Errorf("decode %s action payload: %w", actionDeliver, err)
	}
	return terminalActionResult{
		disposition: "queued",
		smtpDelivery: &smtpDelivery{
			terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER,
			sharedPools:        payload.SharedPools,
		},
	}, nil
}

func resolveDeliverDedicated(raw []byte) (terminalActionResult, error) {
	payload, err := actionvalidation.DecodePayload[actionvalidation.DeliverDedicatedPayload](actionDeliverDedicated, raw)
	if err != nil {
		return terminalActionResult{}, fmt.Errorf("decode %s action payload: %w", actionDeliverDedicated, err)
	}
	poolID, err := actionvalidation.ValidateDeliverDedicatedPayload(payload)
	if err != nil {
		return terminalActionResult{}, fmt.Errorf("validate %s action payload: %w", actionDeliverDedicated, err)
	}
	return terminalActionResult{
		disposition: "queued",
		smtpDelivery: &smtpDelivery{
			terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED,
			poolID:             poolID.String(),
		},
	}, nil
}

func resolveSmarthostRelay(raw []byte) (terminalActionResult, error) {
	payload, err := actionvalidation.DecodePayload[actionvalidation.SmarthostRelayPayload](actionSmarthostRelay, raw)
	if err != nil {
		return terminalActionResult{}, fmt.Errorf("decode %s action payload: %w", actionSmarthostRelay, err)
	}
	relayRef, poolID, err := actionvalidation.ValidateSmarthostRelayPayload(payload)
	if err != nil {
		return terminalActionResult{}, fmt.Errorf("validate %s action payload: %w", actionSmarthostRelay, err)
	}
	delivery := &smtpDelivery{
		terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY,
		relayRef:           relayRef,
	}
	if poolID != uuid.Nil() {
		delivery.poolID = poolID.String()
	}
	return terminalActionResult{
		disposition:  "queued",
		smtpDelivery: delivery,
	}, nil
}

func resolveDrop(raw []byte) (terminalActionResult, error) {
	payload, err := actionvalidation.DecodePayload[actionvalidation.DropPayload](actionDrop, raw)
	if err != nil {
		return terminalActionResult{}, fmt.Errorf("decode %s action payload: %w", actionDrop, err)
	}
	return terminalActionResult{
		disposition: "dropped",
		auditReason: strings.TrimSpace(payload.AuditReason),
	}, nil
}

func resolveReject(raw []byte) (terminalActionResult, error) {
	payload, err := actionvalidation.DecodePayload[actionvalidation.RejectPayload](actionReject, raw)
	if err != nil {
		return terminalActionResult{}, fmt.Errorf("decode %s action payload: %w", actionReject, err)
	}
	smtpError, err := rejectSMTPError(payload)
	if err != nil {
		return terminalActionResult{}, fmt.Errorf("build %s smtp error: %w", actionReject, err)
	}
	return terminalActionResult{
		disposition: "rejected",
		auditReason: strings.TrimSpace(payload.AuditReason),
		smtpError:   smtpError,
	}, nil
}

func resolveDefer(raw []byte) (terminalActionResult, error) {
	payload, err := actionvalidation.DecodePayload[actionvalidation.RejectPayload](actionDefer, raw)
	if err != nil {
		return terminalActionResult{}, fmt.Errorf("decode %s action payload: %w", actionDefer, err)
	}
	// mailpolicy validated the 4xx code and enhanced status already.
	parts := mailpolicy.ParseEnhanced(payload.EnhancedStatusCode)
	return terminalActionResult{
		disposition: "deferred",
		auditReason: strings.TrimSpace(payload.AuditReason),
		smtpError: &ravenserver.SMTPError{
			Code:         payload.SMTPStatusCode,
			EnhancedCode: ravenserver.EnhancedCode{parts[0], parts[1], parts[2]},
			Message:      payload.Message,
		},
	}, nil
}

func rejectSMTPError(p actionvalidation.RejectPayload) (*ravenserver.SMTPError, error) {
	if err := actionvalidation.ValidateRejectPayload(p); err != nil {
		return nil, err
	}

	statusCode := defaultRejectSMTPStatusCode
	if p.SMTPStatusCode != 0 {
		statusCode = p.SMTPStatusCode
	}

	enhancedStatusCode := defaultRejectEnhancedStatusCode
	if value := strings.TrimSpace(p.EnhancedStatusCode); value != "" {
		enhancedStatusCode = value
	}
	parts, err := actionvalidation.ParseEnhancedStatusCode(enhancedStatusCode)
	if err != nil {
		return nil, fmt.Errorf("parse enhanced_status_code %q: %w", enhancedStatusCode, err)
	}
	parsedEnhancedCode := ravenserver.EnhancedCode{parts[0], parts[1], parts[2]}

	message := strings.TrimSpace(p.Message)
	if message == "" {
		message = defaultRejectMessage
	}

	return &ravenserver.SMTPError{
		Code:         statusCode,
		EnhancedCode: parsedEnhancedCode,
		Message:      message,
	}, nil
}

func (d smtpDelivery) deliveryTarget() (*events.SmtpDeliveryTarget, error) {
	switch d.terminalActionType {
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED, events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER:
		return &events.SmtpDeliveryTarget{
			Target: &events.SmtpDeliveryTarget_DirectMx{
				DirectMx: &events.DirectMxDelivery{},
			},
		}, nil
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY:
		return &events.SmtpDeliveryTarget{
			Target: &events.SmtpDeliveryTarget_SmarthostRelay{
				SmarthostRelay: &events.SmarthostRelayDelivery{RelayRef: d.relayRef},
			},
		}, nil
	default:
		return nil, fmt.Errorf("unsupported smtp delivery target %q", d.terminalActionType.String())
	}
}
