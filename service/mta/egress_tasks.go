package mta

import (
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"

	events "corbie.sh/api/proto/gen/corbie/v1"
	egress "corbie.sh/egresspool"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/mail/smtputf8"
	"corbie.sh/routing/actionvalidation"
	routingruntime "corbie.sh/routing/runtime"
	db "corbie.sh/store/postgres/gen"
)

type smtpDelivery struct {
	terminalActionType events.TerminalActionType
	relayRef           string
	poolID             string
}

type mtaTaskInput struct {
	acceptedAt      time.Time
	spoolRoot       string
	workRoot        string
	sessionID       string
	sourceMessageID string
	transactionRef  string
	messagePath     string
	originalHeaders mail.Headers
	arcSealContext  *events.ArcSealContext
	// authenticationResultsHeader is the folded Authentication-Results line
	// prepended to every inbound message copy Corbie emits. Empty for generated
	// messages, which have their own content and no inbound assessment.
	authenticationResultsHeader string
	mailFrom                    string
	recipient                   acceptedRecipient
	listener                    db.Listener
	bodyType                    ravenserver.BodyType
	requiresUTF8                bool
	requireTLS                  bool
	deliveryBy                  *ravenserver.DeliveryBy
	dsnReturn                   ravenserver.DSNReturn
	dsnEnvelopeID               string
	dsnAuthorization            inboundDSNAuthorization
	routingDecision             routingDecision
	terminalAction              events.TerminalActionType
	verdicts                    *events.MtaVerdicts
	// acceptedTaskID is the accepted notification event's task ID for this
	// recipient context. It rides on every egress task the context emits so a
	// client can join a delivery attempt back to the acceptance. Empty for
	// generated tasks that no acceptance produced, such as an SRS return.
	acceptedTaskID string
	// copies, when set, holds the transaction's prepared copies: the payload names its copy in
	// scratch until the copy is accepted. Without it the payload is copied to the shared spool,
	// which only the SRS return outbox still uses.
	copies *scratchCopies
}

type mtaSMTPRelayTaskInput struct {
	mtaTaskInput
	delivery *smtpDelivery
}

func resolveSMTPDelivery(decision routingDecision) (*smtpDelivery, error) {
	switch decision.TerminalAction {
	case actionRelay:
		payload, err := actionvalidation.DecodePayload[actionvalidation.SMTPRelayPayload](actionRelay, decision.TerminalActionPayload)
		if err != nil {
			return nil, fmt.Errorf("decode %s action payload: %w", actionRelay, err)
		}
		relayRef, poolID, err := actionvalidation.ValidateSMTPRelayPayload(payload)
		if err != nil {
			return nil, fmt.Errorf("validate %s action payload: %w", actionRelay, err)
		}
		delivery := &smtpDelivery{
			terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY,
			relayRef:           relayRef,
		}
		if poolID != uuid.Nil {
			delivery.poolID = poolID.String()
		}
		return delivery, nil
	default:
		return nil, fmt.Errorf("%w %q", errUnsupportedMTAAction, decision.TerminalAction)
	}
}

func (d smtpDelivery) deliveryTarget() (*events.SmtpDeliveryTarget, error) {
	switch d.terminalActionType {
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY:
		return &events.SmtpDeliveryTarget{
			Target: &events.SmtpDeliveryTarget_SmarthostRelay{
				SmarthostRelay: &events.SmarthostRelayDelivery{RelayRef: d.relayRef},
			},
		}, nil
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD,
		events.TerminalActionType_TERMINAL_ACTION_TYPE_AUTO_REPLY,
		events.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN:
		return &events.SmtpDeliveryTarget{
			Target: &events.SmtpDeliveryTarget_DirectMx{
				DirectMx: &events.DirectMxDelivery{},
			},
		}, nil
	default:
		return nil, fmt.Errorf("no delivery target for terminal action type %v", d.terminalActionType)
	}
}

func buildMTASideEffectTasks(input mtaTaskInput, sideEffects []actionInstance) ([]egressPublishTask, error) {
	if len(sideEffects) == 0 {
		return nil, nil
	}
	if err := input.validate(); err != nil {
		return nil, err
	}

	tasks := make([]egressPublishTask, 0, len(sideEffects))
	for _, sideEffect := range sideEffects {
		var (
			task egressPublishTask
			err  error
		)
		sideEffectInput := input
		if recipientAddress := strings.TrimSpace(sideEffect.RecipientAddress); recipientAddress != "" {
			sideEffectInput = input.withRecipientAddress(recipientAddress)
		}
		switch sideEffect.ActionType {
		case actionSMTPForward:
			task, err = buildSMTPForwardTask(sideEffectInput, sideEffect.ActionPayload)
		case actionS3Store:
			task, err = buildS3StoreTask(sideEffectInput, sideEffect.ActionPayload)
		default:
			err = fmt.Errorf("%w %q", errUnsupportedMTAAction, sideEffect.ActionType)
		}
		if err != nil {
			removeSpoolFiles(spoolPathsForTasks(tasks))
			return nil, err
		}
		tasks = append(tasks, task)
	}

	return tasks, nil
}

func buildSMTPRelayTask(input mtaSMTPRelayTaskInput) (*events.SmtpEgressTask, error) {
	if err := input.validate(); err != nil {
		return nil, err
	}
	if input.delivery == nil {
		return nil, fmt.Errorf("smtp mta delivery is nil")
	}
	deliveryTarget, err := input.delivery.deliveryTarget()
	if err != nil {
		return nil, err
	}
	taskID := input.taskID("smtp", input.delivery.terminalActionType.String(), input.recipient.address)

	payload, err := input.payload(taskID)
	if err != nil {
		return nil, err
	}

	return &events.SmtpEgressTask{
		Metadata:              input.metadata(taskID),
		Payload:               payload,
		DeliveryTarget:        deliveryTarget,
		SigningPolicy:         events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD,
		ArcSealContext:        cloneArcSealContext(input.arcSealContext),
		InboundFailureContext: inboundFailureContext(input.mtaTaskInput, events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY),
	}, nil
}

func buildSMTPForwardTask(input mtaTaskInput, raw []byte) (egressPublishTask, error) {
	payload, err := actionvalidation.DecodePayload[actionvalidation.SMTPForwardPayload](actionSMTPForward, raw)
	if err != nil {
		return egressPublishTask{}, fmt.Errorf("decode %s action payload: %w", actionSMTPForward, err)
	}
	_, err = actionvalidation.ValidateSMTPForwardPayload(payload)
	if err != nil {
		return egressPublishTask{}, fmt.Errorf("validate %s action payload: %w", actionSMTPForward, err)
	}
	forwardTo := strings.TrimSpace(input.recipient.address)
	if forwardTo == "" {
		return egressPublishTask{}, fmt.Errorf("build %s task: resolved recipient is empty", actionSMTPForward)
	}
	forwardInput := input.withRecipientAddress(forwardTo)
	// Forwarded inbound messages are platform traffic and must not consume the
	// originating listener's transactional or marketing reputation.
	forwardInput.listener.StreamType = egress.StreamTypeSystem
	taskID := forwardInput.taskID("smtp", events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD.String(), forwardTo)
	spooledPayload, err := forwardInput.payload(taskID)
	if err != nil {
		return egressPublishTask{}, err
	}
	deliveryTarget, err := (smtpDelivery{terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD}).deliveryTarget()
	if err != nil {
		return egressPublishTask{}, err
	}
	task := &events.SmtpEgressTask{
		Metadata:              forwardInput.metadata(taskID),
		Payload:               spooledPayload,
		DeliveryTarget:        deliveryTarget,
		SigningPolicy:         events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD,
		ArcSealContext:        cloneArcSealContext(input.arcSealContext),
		InboundFailureContext: inboundFailureContext(forwardInput, events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD),
	}
	return newSMTPPublishTask(task, &smtpDelivery{terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD}, forwardInput.listener.StreamType), nil
}

func inboundFailureContext(input mtaTaskInput, sourceAction events.TerminalActionType) *events.InboundFailureContext {
	allowed := input.dsnAuthorization.Allowed
	if allowed && len(input.recipient.options.Notify) > 0 {
		allowed = false
		for _, notify := range input.recipient.options.Notify {
			if notify == ravenserver.DSNNotifyNever {
				allowed = false
				break
			}
			if notify == ravenserver.DSNNotifyFailure {
				allowed = true
			}
		}
	}
	return &events.InboundFailureContext{
		OriginalMailFrom:   strings.TrimSpace(input.mailFrom),
		ExternalDsnAllowed: allowed,
		Authorization:      input.dsnAuthorization.Method,
		SourceAction:       sourceAction,
	}
}

// acceptedEventTaskID is the stable task ID of this context's accepted
// notification event. Every egress task the context emits carries it as the
// correlation ID that joins an attempt back to the acceptance.
func (input mtaTaskInput) acceptedEventTaskID() string {
	return input.taskID("accepted", "ACCEPTED", input.recipient.address)
}

// buildAcceptedMessage describes the stored copy the accepted notification event links to, and
// returns the copy's scratch path, which still holds its headers.
func buildAcceptedMessage(input mtaTaskInput) (*events.AcceptedMessage, string, error) {
	if input.copies == nil {
		return nil, "", fmt.Errorf("accepted message has no prepared copy")
	}
	taskID := input.acceptedEventTaskID()
	spooledPayload, err := input.payload(taskID)
	if err != nil {
		return nil, "", err
	}
	prepared, ok := input.copies.byPath(spooledPayload.GetSpoolKey())
	if !ok || prepared.object.Key == "" {
		return nil, "", fmt.Errorf("accepted message copy is not stored")
	}
	return &events.AcceptedMessage{
		Metadata: input.metadata(taskID),
		Payload:  storedPayload(spooledPayload, prepared.object),
		Verdicts: cloneMtaVerdicts(input.verdicts),
	}, prepared.path, nil
}

func buildS3StoreTask(input mtaTaskInput, raw []byte) (egressPublishTask, error) {
	payload, err := actionvalidation.DecodePayload[actionvalidation.S3StorePayload](actionS3Store, raw)
	if err != nil {
		return egressPublishTask{}, fmt.Errorf("decode %s action payload: %w", actionS3Store, err)
	}
	storageRef, objectKey, err := actionvalidation.ValidateS3StorePayload(payload)
	if err != nil {
		return egressPublishTask{}, fmt.Errorf("validate %s action payload: %w", actionS3Store, err)
	}
	taskID := input.taskID("s3", actionS3Store+"/"+objectKey, input.recipient.address)
	spooledPayload, err := input.payload(taskID)
	if err != nil {
		return egressPublishTask{}, err
	}

	task := &events.S3EgressTask{
		Metadata: input.metadata(taskID),
		Payload:  spooledPayload,
		Destination: &events.S3Destination{
			StorageRef: storageRef,
			ObjectKey:  objectKey,
		},
	}
	return newEgressPublishTask(s3EgressSubject, task), nil
}

func buildMTAPayload(spoolRoot string, tenantID, listenerID uuid.UUID, sessionID, taskID string, acceptedAt time.Time, messagePath, prependHeaders string, headerOps []actionvalidation.ModifyHeaderOperation, envelope *events.Envelope) (*events.Payload, error) {
	spoolPath, totalBytes, err := copyEditedMessageToSpool(
		spoolRoot,
		mtaTaskSpoolRelativePath(tenantID, listenerID, sessionID, taskID, acceptedAt),
		messagePath,
		[]byte(prependHeaders),
		headerOps,
	)
	if err != nil {
		return nil, err
	}

	return &events.Payload{
		SizeBytes: totalBytes,
		Envelope:  envelope,
		SpoolKey:  spoolPath,
	}, nil
}

func routingDecisionProto(decision routingDecision, terminalActionType events.TerminalActionType) *events.RoutingDecision {
	proto := routingruntime.RoutingDecisionProto(decision.Outcome, terminalActionType)
	proto.UsedListenerDefault = decision.UsedListenerDefault
	return proto
}

func mtaVerdictsProto(verdicts mailfacts.Verdicts) *events.MtaVerdicts {
	return &events.MtaVerdicts{
		Action:        verdicts.Action,
		Score:         verdicts.Score,
		RequiredScore: verdicts.RequiredScore,
		IsSpam:        verdicts.IsSpam,
		HasMalware:    verdicts.HasMalware,
		MalwareNames:  append([]string(nil), verdicts.MalwareNames...),
		IsSkipped:     verdicts.IsSkipped,
		Error:         verdicts.Error,
	}
}

func cloneMtaVerdicts(verdicts *events.MtaVerdicts) *events.MtaVerdicts {
	if verdicts == nil {
		return nil
	}
	return &events.MtaVerdicts{
		Action:        verdicts.GetAction(),
		Score:         verdicts.GetScore(),
		RequiredScore: verdicts.GetRequiredScore(),
		IsSpam:        verdicts.GetIsSpam(),
		HasMalware:    verdicts.GetHasMalware(),
		MalwareNames:  append([]string(nil), verdicts.GetMalwareNames()...),
		IsSkipped:     verdicts.GetIsSkipped(),
		Error:         verdicts.GetError(),
	}
}

func terminalActionTypeForDecision(decision routingDecision) (events.TerminalActionType, error) {
	switch decision.TerminalAction {
	case actionRelay:
		return events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY, nil
	case actionAutoReply:
		return events.TerminalActionType_TERMINAL_ACTION_TYPE_AUTO_REPLY, nil
	case actionDrop:
		return events.TerminalActionType_TERMINAL_ACTION_TYPE_DROP, nil
	case actionReject:
		return events.TerminalActionType_TERMINAL_ACTION_TYPE_REJECT, nil
	default:
		return events.TerminalActionType_TERMINAL_ACTION_TYPE_UNSPECIFIED, fmt.Errorf("%w %q", errUnsupportedMTAAction, decision.TerminalAction)
	}
}

func toEgressBodyType(bodyType ravenserver.BodyType) (events.BodyType, error) {
	switch bodyType {
	case "", ravenserver.Body7Bit:
		return events.BodyType_BODY_TYPE_7BIT, nil
	case ravenserver.Body8BitMIME:
		return events.BodyType_BODY_TYPE_8BITMIME, nil
	case ravenserver.BodyBinaryMIME:
		return events.BodyType_BODY_TYPE_BINARYMIME, nil
	default:
		return events.BodyType_BODY_TYPE_UNSPECIFIED, fmt.Errorf("unsupported smtp mta body type %q", bodyType)
	}
}

func toEgressRecipient(recipient acceptedRecipient) (*events.Recipient, error) {
	address := strings.TrimSpace(recipient.address)
	if address == "" {
		return nil, fmt.Errorf("smtp mta recipient address is empty")
	}

	out := &events.Recipient{Address: address}
	if originalRecipient := strings.TrimSpace(recipient.options.OriginalRecipient); originalRecipient != "" {
		out.DsnOrcpt = originalRecipient
	}
	if len(recipient.options.Notify) == 0 {
		return out, nil
	}

	out.DsnNotify = make([]events.DsnNotify, 0, len(recipient.options.Notify))
	for _, notify := range recipient.options.Notify {
		mapped, err := toEgressNotify(notify)
		if err != nil {
			return nil, err
		}
		out.DsnNotify = append(out.DsnNotify, mapped)
	}
	return out, nil
}

func toEgressNotify(notify ravenserver.DSNNotify) (events.DsnNotify, error) {
	switch notify {
	case ravenserver.DSNNotifyNever:
		return events.DsnNotify_DSN_NOTIFY_NEVER, nil
	case ravenserver.DSNNotifySuccess:
		return events.DsnNotify_DSN_NOTIFY_SUCCESS, nil
	case ravenserver.DSNNotifyFailure:
		return events.DsnNotify_DSN_NOTIFY_FAILURE, nil
	case ravenserver.DSNNotifyDelay:
		return events.DsnNotify_DSN_NOTIFY_DELAY, nil
	default:
		return events.DsnNotify_DSN_NOTIFY_UNSPECIFIED, fmt.Errorf("unsupported smtp mta DSN notify value %q", notify)
	}
}

func toEgressDSNParameters(ret ravenserver.DSNReturn, envelopeID string) (*events.DsnParameters, error) {
	if ret == "" && strings.TrimSpace(envelopeID) == "" {
		return nil, nil
	}

	mappedRet, err := toEgressDSNRet(ret)
	if err != nil {
		return nil, err
	}
	return &events.DsnParameters{Ret: mappedRet, Envid: strings.TrimSpace(envelopeID)}, nil
}

func toEgressDSNRet(ret ravenserver.DSNReturn) (events.DsnRet, error) {
	switch ret {
	case "":
		return events.DsnRet_DSN_RET_UNSPECIFIED, nil
	case ravenserver.DSNReturnFull:
		return events.DsnRet_DSN_RET_FULL, nil
	case ravenserver.DSNReturnHeaders:
		return events.DsnRet_DSN_RET_HDRS, nil
	default:
		return events.DsnRet_DSN_RET_UNSPECIFIED, fmt.Errorf("unsupported smtp mta DSN return value %q", ret)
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
		return events.DeliveryByMode_DELIVERY_BY_MODE_UNSPECIFIED, fmt.Errorf("unsupported smtp mta DELIVERBY mode %q", mode)
	}
}

func (input mtaTaskInput) validate() error {
	if input.recipient.route.TenantID == uuid.Nil {
		return fmt.Errorf("smtp mta tenant id is not resolved")
	}
	if input.listener.ID == uuid.Nil {
		return fmt.Errorf("smtp mta listener id is not resolved")
	}
	if input.acceptedAt.IsZero() {
		return fmt.Errorf("smtp mta accepted time is not set")
	}
	if strings.TrimSpace(input.spoolRoot) == "" {
		return fmt.Errorf("smtp mta spool root is empty")
	}
	if strings.TrimSpace(input.messagePath) == "" {
		return fmt.Errorf("smtp mta message path is empty")
	}
	if input.terminalAction == events.TerminalActionType_TERMINAL_ACTION_TYPE_UNSPECIFIED {
		return fmt.Errorf("smtp mta terminal action is not resolved")
	}
	return nil
}

func (input mtaTaskInput) workSpoolRoot() string {
	if strings.TrimSpace(input.workRoot) != "" {
		return input.workRoot
	}
	return input.spoolRoot
}

func (input mtaTaskInput) envelope() (*events.Envelope, error) {
	bodyType, err := toEgressBodyType(input.bodyType)
	if err != nil {
		return nil, err
	}
	recipient, err := toEgressRecipient(input.recipient)
	if err != nil {
		return nil, err
	}
	dsn, err := toEgressDSNParameters(input.dsnReturn, input.dsnEnvelopeID)
	if err != nil {
		return nil, err
	}
	deliveryBy, err := toEgressDeliveryBy(input.deliveryBy)
	if err != nil {
		return nil, err
	}
	return &events.Envelope{
		MailFrom:         input.mailFrom,
		RcptTo:           []*events.Recipient{recipient},
		BodyType:         bodyType,
		RequiresSmtputf8: input.requiresUTF8,
		Dsn:              dsn,
		RequireTls:       input.requireTLS,
		DeliveryBy:       deliveryBy,
	}, nil
}

func (input mtaTaskInput) payload(taskID string) (*events.Payload, error) {
	envelope, err := input.envelope()
	if err != nil {
		return nil, err
	}
	if input.copies != nil {
		prepared, err := input.prepareCopy()
		if err != nil {
			return nil, err
		}
		return &events.Payload{SizeBytes: prepared.size, Envelope: envelope, SpoolKey: prepared.path}, nil
	}
	return buildMTAPayload(
		input.spoolRoot,
		input.recipient.route.TenantID,
		input.listener.ID,
		input.sessionID,
		taskID,
		input.acceptedAt,
		input.messagePath,
		input.authenticationResultsHeader,
		input.routingDecision.HeaderOperations,
		envelope,
	)
}

// prepareCopy prepares the copy this input's tasks carry: its message with the Authentication-Results
// line and the routing script's header edits.
func (input mtaTaskInput) prepareCopy() (*scratchCopy, error) {
	return input.copies.prepare(input.recipient.route.TenantID, input.messagePath,
		input.authenticationResultsHeader, input.routingDecision.HeaderOperations)
}

func (input mtaTaskInput) metadata(taskID string) *events.EgressMetadata {
	originatedAtUnixMS := input.acceptedAt.UTC().UnixMilli()
	messageRef := strings.TrimSpace(input.transactionRef)
	if messageRef == "" {
		messageRef = strings.TrimSpace(input.sourceMessageID)
	}
	metadata := &events.EgressMetadata{
		TaskId:                 taskID,
		TenantId:               input.recipient.route.TenantID.String(),
		ListenerId:             input.listener.ID.String(),
		AcceptedAtUtc:          input.acceptedAt.UTC().Unix(),
		TaskOriginatedAtUnixMs: &originatedAtUnixMS,
		RoutingDecision:        routingDecisionProto(input.routingDecision, input.terminalAction),
		MailDirection:          events.MailDirection_MAIL_DIRECTION_INBOUND,
		MailStreamType:         toEgressMailStreamType(input.listener.StreamType),
		MessageRef:             messageRef,
	}
	if input.acceptedTaskID != "" {
		acceptedTaskID := input.acceptedTaskID
		metadata.AcceptedTaskId = &acceptedTaskID
	}
	return metadata
}

func (input mtaTaskInput) taskID(channel, action, recipient string) string {
	source := strings.TrimSpace(input.transactionRef)
	if source == "" {
		source = strings.TrimSpace(input.sourceMessageID)
	}
	if source == "" {
		source = input.sessionID
	}
	return mailledger.DeterministicTaskID(source, channel, recipient, action)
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

func cloneArcSealContext(context *events.ArcSealContext) *events.ArcSealContext {
	if context == nil {
		return nil
	}
	return &events.ArcSealContext{
		AuthenticationResults: context.GetAuthenticationResults(),
		ChainValidation:       context.GetChainValidation(),
	}
}

func (input mtaTaskInput) withRecipientAddress(address string) mtaTaskInput {
	clone := input
	clone.recipient = input.recipient
	clone.recipient.address = address
	// The SMTPUTF8 requirement depends on the envelope recipient, so replacing
	// the accepted recipient (a forward or side-effect destination) must
	// re-derive the flag instead of keeping the accepted recipient's value.
	clone.requiresUTF8 = smtputf8.Requires(input.mailFrom, []string{address}, input.originalHeaders.ToRaw())
	return clone
}
