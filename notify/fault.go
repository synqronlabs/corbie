// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package notify

import (
	"encoding/json"
	"fmt"
	"time"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

// FaultPayload is the v1 body of a listener's fault event. An MTA routing
// script fault defers the message with a 4xx, so the sender retries and no
// accepted event is published; this event is how the tenant learns why.
// Fault events are sampled: SuppressedFaults counts the faults of the same
// revision this producer did not report since its previous fault event.
type FaultPayload struct {
	TenantID         string        `json:"tenant_id"`
	ListenerID       string        `json:"listener_id"`
	MessageRef       string        `json:"message_ref"`
	OccurredAtUTC    int64         `json:"occurred_at_utc"`
	ScriptRevisionID string        `json:"script_revision_id"`
	ScriptRevision   int32         `json:"script_revision"`
	MailFrom         string        `json:"mail_from"`
	Recipient        string        `json:"recipient"`
	SMTPResponse     string        `json:"smtp_response"`
	Fault            RoutingFault  `json:"fault"`
	Log              []string      `json:"log"`
	HTTPCalls        []RoutingHTTP `json:"http_calls,omitempty"`
	SuppressedFaults uint64        `json:"suppressed_faults"`
}

// FaultInput describes one faulted recipient context.
type FaultInput struct {
	TenantID         string
	ListenerID       string
	MessageRef       string
	MailFrom         string
	Recipient        string
	SMTPResponse     string
	Decision         *events.RoutingDecision
	SuppressedFaults uint64
	OccurredAt       time.Time
}

// FaultEventID is the stable dedupe identity of one fault event, so a retried
// publish of the same report does not appear twice in the stream.
func FaultEventID(messageRef, listenerID string) string {
	return "fault:" + messageRef + ":" + listenerID
}

// BuildFaultPayload encodes a fault event body. It fails when the decision
// carries no fault, since a fault event without one would explain nothing.
func BuildFaultPayload(input FaultInput) ([]byte, error) {
	decision := RoutingDecisionPayload(input.Decision)
	if decision.Fault == nil {
		return nil, fmt.Errorf("fault event requires a routing fault")
	}
	payload := FaultPayload{
		TenantID:         input.TenantID,
		ListenerID:       input.ListenerID,
		MessageRef:       input.MessageRef,
		OccurredAtUTC:    input.OccurredAt.UTC().Unix(),
		ScriptRevisionID: decision.ScriptRevisionID,
		ScriptRevision:   decision.ScriptRevision,
		MailFrom:         input.MailFrom,
		Recipient:        input.Recipient,
		SMTPResponse:     input.SMTPResponse,
		Fault:            *decision.Fault,
		Log:              decision.Log,
		HTTPCalls:        decision.HTTPCalls,
		SuppressedFaults: input.SuppressedFaults,
	}
	if payload.Log == nil {
		payload.Log = []string{}
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode fault notification: %w", err)
	}
	return out, nil
}
