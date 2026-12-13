// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"fmt"
	"strings"
	"time"

	routingruntime "corbie.sh/routing/runtime"

	"uuid"

	ravenserver "github.com/synqronlabs/raven/server"

	events "corbie.sh/api/proto/gen/corbie/v1"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/smtputf8"
)

type egressTaskInput struct {
	tenantID   uuid.UUID
	listenerID uuid.UUID
	domain     string
	acceptedAt time.Time
	// copy is the transaction's copy of the message in scratch, which every task carries.
	copy     *scratchCopy
	mailFrom string
	// signingDomain, when set, signs the tasks in place of the reverse path's domain.
	signingDomain   string
	recipients      []string
	bodyType        ravenserver.BodyType
	requireTLS      bool
	deliveryBy      *ravenserver.DeliveryBy
	headerPlan      headerPlan
	transactionRef  string
	bodyPath        string
	streamType      string
	routingDecision routingDecision
	deduplicate     bool
}

func buildEgressTasks(input egressTaskInput, delivery *smtpDelivery) ([]*events.SmtpEgressTask, error) {
	if err := input.validate(delivery); err != nil {
		return nil, err
	}
	// SMTPUTF8 is required only when the accepted envelope or headers contain
	// non-ASCII text, not merely because the client asserted the parameter.
	requiresSMTPUTF8 := smtputf8.Requires(input.mailFrom, input.recipients, input.headerPlan.headerBlock)
	if _, err := uuid.Parse(strings.TrimSpace(input.transactionRef)); err != nil {
		return nil, fmt.Errorf("submission transaction reference is invalid: %w", err)
	}
	bodyType, err := toBodyType(input.bodyType)
	if err != nil {
		return nil, err
	}
	deliveryTarget, err := delivery.deliveryTarget()
	if err != nil {
		return nil, err
	}
	originatedAtUnixMS := input.acceptedAt.UTC().UnixMilli()
	shared := egressShared{
		requiresSMTPUTF8:   requiresSMTPUTF8,
		bodyType:           bodyType,
		deliveryTarget:     deliveryTarget,
		acceptedAtUnix:     input.acceptedAt.UTC().Unix(),
		originatedAtUnixMS: &originatedAtUnixMS,
	}

	tasks := make([]*events.SmtpEgressTask, 0, len(input.recipients))
	for index, recipient := range input.recipients {
		task, err := input.task(delivery, shared, index, recipient)
		if err != nil {
			return nil, err
		}
		tasks = append(tasks, task)
	}
	return tasks, nil
}

// validate checks that the transaction resolved everything a task carries.
func (input egressTaskInput) validate(delivery *smtpDelivery) error {
	switch {
	case delivery == nil:
		return fmt.Errorf("submission smtp delivery is nil")
	case input.tenantID == uuid.Nil():
		return fmt.Errorf("submission tenant id is not resolved")
	case input.listenerID == uuid.Nil():
		return fmt.Errorf("submission listener id is not resolved")
	case input.acceptedAt.IsZero():
		return fmt.Errorf("submission accepted time is not set")
	case input.copy == nil:
		return fmt.Errorf("submission message copy is missing")
	case len(input.recipients) == 0:
		return fmt.Errorf("submission recipients are empty")
	case len(input.headerPlan.headerBlock) == 0:
		return fmt.Errorf("submission header block is empty")
	}
	return nil
}

// egressShared is what every recipient's task of one transaction shares.
type egressShared struct {
	requiresSMTPUTF8   bool
	bodyType           events.BodyType
	deliveryTarget     *events.SmtpDeliveryTarget
	acceptedAtUnix     int64
	originatedAtUnixMS *int64
}

// task builds the egress task for one recipient.
func (input egressTaskInput) task(delivery *smtpDelivery, shared egressShared, index int, recipient string) (*events.SmtpEgressTask, error) {
	recipient = strings.TrimSpace(recipient)
	if recipient == "" {
		return nil, fmt.Errorf("submission recipient at index %d is empty", index)
	}
	deliveryBy, err := toEgressDeliveryBy(input.deliveryBy)
	if err != nil {
		return nil, err
	}
	taskAction := delivery.terminalActionType.String()
	if input.deduplicate {
		taskAction = "message-id-deduplicated"
	}
	metadata := &events.EgressMetadata{
		TaskId:                 mailledger.DeterministicTaskID(input.transactionRef, "smtp", recipient, taskAction),
		TenantId:               input.tenantID.String(),
		ListenerId:             input.listenerID.String(),
		AcceptedAtUtc:          shared.acceptedAtUnix,
		TaskOriginatedAtUnixMs: shared.originatedAtUnixMS,
		RoutingDecision:        routingDecisionProto(input.routingDecision, delivery.terminalActionType),
		MailDirection:          events.MailDirection_MAIL_DIRECTION_OUTBOUND,
		MailStreamType:         toEgressMailStreamType(input.streamType),
		MessageRef:             input.transactionRef,
	}
	recipientHeaders, err := input.headerPlan.recipientHeaders(input.domain)
	if err != nil {
		return nil, fmt.Errorf("build smtp egress headers for recipient %q: %w", recipient, err)
	}
	return &events.SmtpEgressTask{
		Metadata: metadata,
		Payload: input.copy.payload(&events.Envelope{
			MailFrom:         input.mailFrom,
			RcptTo:           []*events.Recipient{{Address: recipient}},
			BodyType:         shared.bodyType,
			RequiresSmtputf8: shared.requiresSMTPUTF8,
			RequireTls:       input.requireTLS,
			DeliveryBy:       deliveryBy,
		}),
		DeliveryTarget:        delivery.deliveryTargetOrClone(shared.deliveryTarget),
		SigningPolicy:         events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD,
		StandardSigningDomain: input.signingDomain,
		HeaderBlock:           []byte(recipientHeaders),
	}, nil
}

func buildDroppedAcceptanceTask(input egressTaskInput) (*events.SmtpEgressTask, error) {
	if len(input.recipients) != 1 {
		return nil, fmt.Errorf("submission notification requires exactly one recipient")
	}
	bodyType, err := toBodyType(input.bodyType)
	if err != nil {
		return nil, err
	}
	deliveryBy, err := toEgressDeliveryBy(input.deliveryBy)
	if err != nil {
		return nil, err
	}
	recipient := strings.TrimSpace(input.recipients[0])
	taskID := mailledger.DeterministicTaskID(input.transactionRef, "smtp-notification", recipient, "accepted")
	if input.copy == nil {
		return nil, fmt.Errorf("submission message copy is missing")
	}
	payload := input.copy.payload(&events.Envelope{
		MailFrom: input.mailFrom,
		RcptTo:   []*events.Recipient{{Address: recipient}},
		BodyType: bodyType, RequiresSmtputf8: smtputf8.Requires(input.mailFrom, input.recipients, input.headerPlan.headerBlock),
		RequireTls: input.requireTLS, DeliveryBy: deliveryBy,
	})
	acceptedAtUnix := input.acceptedAt.UTC().Unix()
	originatedAtUnixMS := input.acceptedAt.UTC().UnixMilli()
	metadata := &events.EgressMetadata{
		TaskId: taskID, TenantId: input.tenantID.String(), ListenerId: input.listenerID.String(),
		AcceptedAtUtc: acceptedAtUnix, TaskOriginatedAtUnixMs: &originatedAtUnixMS,
		RoutingDecision: routingDecisionProto(input.routingDecision, events.TerminalActionType_TERMINAL_ACTION_TYPE_DROP),
		MailDirection:   events.MailDirection_MAIL_DIRECTION_OUTBOUND,
		MailStreamType:  toEgressMailStreamType(input.streamType), MessageRef: input.transactionRef,
	}
	return &events.SmtpEgressTask{Metadata: metadata, Payload: payload}, nil
}

func toEgressMailStreamType(streamType string) events.MailStreamType {
	switch strings.ToLower(strings.TrimSpace(streamType)) {
	case "transactional":
		return events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL
	case "marketing":
		return events.MailStreamType_MAIL_STREAM_TYPE_MARKETING
	case "system":
		return events.MailStreamType_MAIL_STREAM_TYPE_SYSTEM
	default:
		return events.MailStreamType_MAIL_STREAM_TYPE_UNSPECIFIED
	}
}

func routingDecisionProto(decision routingDecision, terminalActionType events.TerminalActionType) *events.RoutingDecision {
	proto := routingruntime.RoutingDecisionProto(decision.Outcome, terminalActionType)
	proto.UsedListenerDefault = decision.UsedListenerDefault
	return proto
}

func toBodyType(bodyType ravenserver.BodyType) (events.BodyType, error) {
	switch bodyType {
	case "", ravenserver.Body7Bit:
		return events.BodyType_BODY_TYPE_7BIT, nil
	case ravenserver.Body8BitMIME:
		return events.BodyType_BODY_TYPE_8BITMIME, nil
	case ravenserver.BodyBinaryMIME:
		return events.BodyType_BODY_TYPE_BINARYMIME, nil
	default:
		return events.BodyType_BODY_TYPE_UNSPECIFIED, fmt.Errorf("unsupported submission body type %q", bodyType)
	}
}

func toEgressDeliveryBy(deliveryBy *ravenserver.DeliveryBy) (*events.DeliveryBy, error) {
	if deliveryBy == nil {
		return nil, nil
	}

	mode, err := toEgressDeliveryByMode(deliveryBy.Mode)
	if err != nil {
		return nil, err
	}

	return &events.DeliveryBy{
		Seconds: deliveryBy.Seconds,
		Mode:    mode,
		Trace:   deliveryBy.Trace,
	}, nil
}

func toEgressDeliveryByMode(mode ravenserver.DeliveryByMode) (events.DeliveryByMode, error) {
	switch mode {
	case ravenserver.DeliveryByModeNotify:
		return events.DeliveryByMode_DELIVERY_BY_MODE_NOTIFY, nil
	case ravenserver.DeliveryByModeReturn:
		return events.DeliveryByMode_DELIVERY_BY_MODE_RETURN, nil
	default:
		return events.DeliveryByMode_DELIVERY_BY_MODE_UNSPECIFIED, fmt.Errorf("unsupported submission DELIVERBY mode %q", mode)
	}
}

func (d smtpDelivery) deliveryTargetOrClone(prebuilt *events.SmtpDeliveryTarget) *events.SmtpDeliveryTarget {
	if prebuilt == nil {
		target, err := d.deliveryTarget()
		if err != nil {
			return nil
		}
		return target
	}
	switch target := prebuilt.GetTarget().(type) {
	case *events.SmtpDeliveryTarget_DirectMx:
		return &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_DirectMx{DirectMx: &events.DirectMxDelivery{}}}
	case *events.SmtpDeliveryTarget_SmarthostRelay:
		return &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_SmarthostRelay{SmarthostRelay: &events.SmarthostRelayDelivery{RelayRef: target.SmarthostRelay.GetRelayRef()}}}
	default:
		return nil
	}
}
