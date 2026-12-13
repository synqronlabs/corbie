// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"fmt"
	"os"
	"strings"
	"time"

	"uuid"

	ravenmail "github.com/synqronlabs/raven/mail"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/mail/mailaddr"
)

// ValidateTask rejects malformed tasks, missing delivery targets, or expired
// deadlines before any delivery work.
func ValidateTask(task *events.SmtpEgressTask, now time.Time) error {
	if task == nil {
		return fmt.Errorf("smtp egress task is nil")
	}
	if task.GetMetadata() == nil {
		return fmt.Errorf("smtp egress task metadata is nil")
	}
	if strings.TrimSpace(task.GetMetadata().GetTaskId()) == "" {
		return fmt.Errorf("smtp egress task_id is empty")
	}
	if _, err := uuid.Parse(task.GetMetadata().GetTenantId()); err != nil {
		return fmt.Errorf("smtp egress tenant_id is invalid: %w", err)
	}
	if _, err := uuid.Parse(task.GetMetadata().GetListenerId()); err != nil {
		return fmt.Errorf("smtp egress listener_id is invalid: %w", err)
	}
	if task.GetPayload() == nil {
		return fmt.Errorf("smtp egress payload is nil")
	}
	if task.GetPayload().GetEnvelope() == nil {
		return fmt.Errorf("smtp egress payload envelope is nil")
	}
	if strings.TrimSpace(task.GetPayload().GetSpoolKey()) == "" {
		return fmt.Errorf("smtp egress payload spool_path is empty")
	}
	if task.GetPayload().GetSizeBytes() <= 0 {
		return fmt.Errorf("smtp egress payload size_bytes must be positive")
	}
	if task.GetDeliveryTarget() == nil {
		return fmt.Errorf("smtp egress delivery_target is nil")
	}
	deadline, err := EffectiveDeadline(task)
	if err != nil {
		return err
	}
	if !now.Before(deadline) {
		return ErrTaskExpired
	}
	return nil
}

// ErrTaskExpired is returned by ValidateTask for a task past its effective deadline.
var ErrTaskExpired = fmt.Errorf("smtp egress task expired")

// ValidateSpoolFile checks that the task's spool file exists, is regular,
// and matches the declared size.
func ValidateSpoolFile(task *events.SmtpEgressTask) error {
	path := task.GetPayload().GetSpoolKey()
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("stat smtp egress spool file %q: %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("smtp egress spool path %q is not a regular file", path)
	}
	if info.Size() != task.GetPayload().GetSizeBytes() {
		return fmt.Errorf("smtp egress spool size mismatch for %q: got %d want %d", path, info.Size(), task.GetPayload().GetSizeBytes())
	}
	return nil
}

// RavenEnvelope builds the SMTP envelope for a task, resolving sender and
// recipient paths with the delivery-by extension when present.
func RavenEnvelope(task *events.SmtpEgressTask, now time.Time, size int64) (ravenmail.Envelope, error) {
	env := task.GetPayload().GetEnvelope()
	from, err := ravenPath(env.GetMailFrom())
	if err != nil {
		return ravenmail.Envelope{}, fmt.Errorf("parse MAIL FROM: %w", err)
	}
	recipients := env.GetRcptTo()
	if len(recipients) == 0 {
		return ravenmail.Envelope{}, fmt.Errorf("smtp egress task has no recipients")
	}
	to := make([]ravenmail.Recipient, 0, len(recipients))
	for _, rcpt := range recipients {
		if rcpt == nil {
			return ravenmail.Envelope{}, fmt.Errorf("smtp egress recipient is nil")
		}
		path, err := ravenPath(rcpt.GetAddress())
		if err != nil {
			return ravenmail.Envelope{}, fmt.Errorf("parse RCPT TO %q: %w", rcpt.GetAddress(), err)
		}
		out := ravenmail.Recipient{Address: path}
		dsn, err := ravenRecipientDSN(rcpt)
		if err != nil {
			return ravenmail.Envelope{}, err
		}
		out.DSNParams = dsn
		to = append(to, out)
	}

	deliveryBy, err := ravenDeliveryBy(task, now)
	if err != nil {
		return ravenmail.Envelope{}, err
	}
	return ravenmail.Envelope{
		From:       from,
		To:         to,
		BodyType:   ravenBodyType(env.GetBodyType()),
		Size:       size,
		SMTPUTF8:   env.GetRequiresSmtputf8(),
		RequireTLS: env.GetRequireTls(),
		DeliveryBy: deliveryBy,
		EnvID:      strings.TrimSpace(env.GetDsn().GetEnvid()),
		DSNParams:  ravenEnvelopeDSN(env.GetDsn()),
	}, nil
}

func ravenPath(value string) (ravenmail.Path, error) {
	value = strings.TrimSpace(value)
	if value == "" || value == "<>" {
		return ravenmail.Path{}, nil
	}
	addr, err := mailaddr.ParseEnvelope(value)
	if err != nil {
		return ravenmail.Path{}, err
	}
	return ravenmail.Path{Mailbox: addr}, nil
}

func ravenBodyType(value events.BodyType) ravenmail.BodyType {
	switch value {
	case events.BodyType_BODY_TYPE_8BITMIME:
		return ravenmail.BodyType8BitMIME
	case events.BodyType_BODY_TYPE_BINARYMIME:
		return ravenmail.BodyTypeBinaryMIME
	default:
		return ravenmail.BodyType7Bit
	}
}

func ravenEnvelopeDSN(dsn *events.DsnParameters) *ravenmail.DSNEnvelopeParams {
	if dsn == nil {
		return nil
	}
	switch dsn.GetRet() {
	case events.DsnRet_DSN_RET_FULL:
		return &ravenmail.DSNEnvelopeParams{RET: "FULL"}
	case events.DsnRet_DSN_RET_HDRS:
		return &ravenmail.DSNEnvelopeParams{RET: "HDRS"}
	default:
		if strings.TrimSpace(dsn.GetEnvid()) != "" {
			return &ravenmail.DSNEnvelopeParams{}
		}
		return nil
	}
}

func ravenRecipientDSN(rcpt *events.Recipient) (*ravenmail.DSNRecipientParams, error) {
	if len(rcpt.GetDsnNotify()) == 0 && strings.TrimSpace(rcpt.GetDsnOrcpt()) == "" {
		return nil, nil
	}
	params := &ravenmail.DSNRecipientParams{ORcpt: strings.TrimSpace(rcpt.GetDsnOrcpt())}
	for _, notify := range rcpt.GetDsnNotify() {
		switch notify {
		case events.DsnNotify_DSN_NOTIFY_NEVER:
			if len(rcpt.GetDsnNotify()) > 1 {
				return nil, fmt.Errorf("smtp egress DSN NOTIFY=NEVER is mutually exclusive")
			}
			params.Notify = append(params.Notify, "NEVER")
		case events.DsnNotify_DSN_NOTIFY_SUCCESS:
			params.Notify = append(params.Notify, "SUCCESS")
		case events.DsnNotify_DSN_NOTIFY_FAILURE:
			params.Notify = append(params.Notify, "FAILURE")
		case events.DsnNotify_DSN_NOTIFY_DELAY:
			params.Notify = append(params.Notify, "DELAY")
		case events.DsnNotify_DSN_NOTIFY_UNSPECIFIED:
		default:
			return nil, fmt.Errorf("smtp egress unsupported DSN NOTIFY value %v", notify)
		}
	}
	return params, nil
}

func ravenDeliveryBy(task *events.SmtpEgressTask, now time.Time) (*ravenmail.DeliveryBy, error) {
	source := task.GetPayload().GetEnvelope().GetDeliveryBy()
	if source == nil {
		return nil, nil
	}
	remaining, _, err := RemainingDeliveryBy(task, now)
	if err != nil {
		return nil, err
	}
	if remaining <= 0 {
		return nil, ErrTaskExpired
	}
	var mode ravenmail.DeliveryByMode
	switch source.GetMode() {
	case events.DeliveryByMode_DELIVERY_BY_MODE_NOTIFY:
		mode = ravenmail.DeliveryByModeNotify
	case events.DeliveryByMode_DELIVERY_BY_MODE_RETURN:
		mode = ravenmail.DeliveryByModeReturn
	default:
		return nil, fmt.Errorf("smtp egress unsupported DELIVERBY mode %v", source.GetMode())
	}
	return &ravenmail.DeliveryBy{
		Seconds: remaining,
		Mode:    mode,
		Trace:   source.GetTrace(),
	}, nil
}

// RecipientDomain returns the lowercased domain of the first recipient, or
// empty when missing or unparsable.
func RecipientDomain(task *events.SmtpEgressTask) string {
	rcptTo := task.GetPayload().GetEnvelope().GetRcptTo()
	if len(rcptTo) == 0 {
		return ""
	}
	addr, err := mailaddr.ParseEnvelope(rcptTo[0].GetAddress())
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.Trim(addr.Domain, "."))
}

// SenderDomain returns the lowercased domain of the envelope sender, or
// empty when missing or unparsable.
func SenderDomain(task *events.SmtpEgressTask) string {
	addr, err := mailaddr.ParseEnvelope(task.GetPayload().GetEnvelope().GetMailFrom())
	if err != nil {
		return ""
	}
	return strings.ToLower(strings.Trim(addr.Domain, "."))
}
