// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package accept

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"uuid"

	"github.com/jackc/pgx/v5"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/mail/feedbackreport"
	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/mailaddr"
	"corbie.sh/mail/srs"
	db "corbie.sh/store/postgres/gen"
)

const (
	feedbackIDHeader         = feedbackreport.FeedbackIDHeader
	feedbackEnvelopeIDPrefix = "corbie."
)

// errNoSendingDomain marks a reverse path with no verified, sending-enabled domain of the workspace.
// Such a sender gets no feedback token; any other lookup failure fails the task, so the accept path
// answers 451 and the client retries rather than sending without a token.
var errNoSendingDomain = errors.New("no verified sending domain")

// feedbackRef is a minted delivery token: the task's reverse path becomes its bounce address once
// the task is signed, because DKIM picks its domain from the reverse path the sender gave.
type feedbackRef struct {
	token         string
	bounceAddress string
}

// addFeedback returns the feedback headers the task carries: the one-click unsubscribe headers on
// marketing mail, and the Feedback-ID token whose bounce address becomes the task's reverse path.
// Neither applies to forwarded mail or to the DSNs and SRS returns the platform generates. It
// writes the feedback reference the token points to.
func (s *MailSigner) addFeedback(ctx context.Context, task *corbiev1.SmtpEgressTask, message signedMessage) (string, *feedbackRef, error) {
	if s.feedback == nil {
		return "", nil, nil
	}
	policy := task.GetSigningPolicy()
	action := task.GetMetadata().GetRoutingDecision().GetTerminalAction()
	if policy == corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD ||
		action == corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_SRS_RETURN ||
		action == corbiev1.TerminalActionType_TERMINAL_ACTION_TYPE_LOCAL_DSN {
		return "", nil, nil
	}
	oneClick, err := s.oneClickHeaders(task, message)
	if err != nil {
		return "", nil, err
	}
	if policy == corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PLATFORM_DSN {
		return oneClick, nil, nil
	}
	ref, err := s.feedbackToken(ctx, task, message)
	if err != nil || ref == nil {
		return oneClick, nil, err
	}
	return oneClick + feedbackIDHeader + ": " + ref.token + "\r\n", ref, nil
}

func (s *MailSigner) oneClickHeaders(task *corbiev1.SmtpEgressTask, message signedMessage) (string, error) {
	meta := task.GetMetadata()
	return s.feedback.HeaderBlock(message.headers, feedbacktoken.HeaderInput{
		Now:        message.acceptedAt.UTC(),
		TenantID:   meta.GetTenantId(),
		ListenerID: meta.GetListenerId(),
		Recipient:  firstRecipient(task),
		StreamType: streamTypeLabel(meta.GetMailStreamType()),
		MessageRef: strings.TrimSpace(message.headers.Get("Message-ID")),
		TaskID:     meta.GetTaskId(),
	})
}

// feedbackToken mints the task's delivery token and writes its reference. A sender without a
// verified sending domain gets no token; a failed domain lookup is returned.
func (s *MailSigner) feedbackToken(ctx context.Context, task *corbiev1.SmtpEgressTask, message signedMessage) (*feedbackRef, error) {
	env := task.GetPayload().GetEnvelope()
	recipient := firstRecipient(task)
	if strings.TrimSpace(env.GetMailFrom()) == "" || recipient == "" {
		return nil, nil
	}
	meta := task.GetMetadata()
	tenantID, err := uuid.Parse(strings.TrimSpace(meta.GetTenantId()))
	if err != nil {
		return nil, fmt.Errorf("accept: parse feedback tenant ID: %w", err)
	}
	domain, err := s.verifiedSendingDomain(ctx, tenantID, env.GetMailFrom())
	if errors.Is(err, errNoSendingDomain) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("accept: feedback sending domain for tenant %s: %w", tenantID, err)
	}
	token, tokenHash, err := s.feedback.NewDeliveryToken()
	if err != nil {
		return nil, err
	}
	bounceAddress := feedbacktoken.BounceAddress(token, domain)
	if bounceAddress == "" {
		return nil, nil
	}
	if _, err := s.store.InsertFeedbackDeliveryRef(ctx, db.InsertFeedbackDeliveryRefParams{
		TokenHash:           tokenHash,
		TenantID:            tenantID,
		ListenerID:          pgUUID(parseUUID(meta.GetListenerId())),
		Recipient:           recipient,
		NormalizedRecipient: normalizeMailbox(recipient),
		StreamType:          optionalString(streamTypeLabel(meta.GetMailStreamType())),
		MessageRef:          optionalString(message.headers.Get("Message-ID")),
		TaskID:              pgUUID(parseUUID(meta.GetTaskId())),
		MailFrom:            strings.TrimSpace(env.GetMailFrom()),
		BounceAddress:       bounceAddress,
		ExpiresAt:           message.acceptedAt.UTC().Add(s.feedback.TokenTTL()),
	}); err != nil {
		return nil, fmt.Errorf("accept: insert feedback delivery reference: %w", err)
	}
	return &feedbackRef{token: token, bounceAddress: bounceAddress}, nil
}

// apply points the task's reverse path and DSN envelope ID at the token.
func (r *feedbackRef) apply(task *corbiev1.SmtpEgressTask) {
	if r == nil {
		return
	}
	env := task.GetPayload().GetEnvelope()
	env.MailFrom = r.bounceAddress
	if env.GetDsn() == nil {
		env.Dsn = &corbiev1.DsnParameters{}
	}
	if strings.TrimSpace(env.GetDsn().GetEnvid()) == "" {
		env.Dsn.Envid = feedbackEnvelopeIDPrefix + r.token
	}
}

// verifiedSendingDomain returns the closest verified, sending-enabled domain of the workspace that
// owns the reverse path's domain or one of its parents. It returns errNoSendingDomain when there is
// none, and the store's error, with the domain it looked up, when the lookup fails.
func (s *MailSigner) verifiedSendingDomain(ctx context.Context, tenantID uuid.UUID, mailFrom string) (string, error) {
	parsed, err := mailaddr.ParseEnvelope(mailFrom)
	if err != nil {
		return "", fmt.Errorf("%w: parse reverse path: %w", errNoSendingDomain, err)
	}
	for candidate := normalizeDomain(parsed.Domain); candidate != ""; candidate = parentDomain(candidate) {
		row, err := s.store.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: candidate})
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("look up domain %q: %w", candidate, err)
		}
		if !row.SendingEnabled {
			return "", fmt.Errorf("%w: domain %q is not enabled for outbound sending", errNoSendingDomain, candidate)
		}
		if row.Status == nil || !strings.EqualFold(strings.TrimSpace(*row.Status), "verified") {
			return "", fmt.Errorf("%w: sending domain %q is not verified", errNoSendingDomain, candidate)
		}
		return normalizeDomain(row.DomainName), nil
	}
	return "", fmt.Errorf("%w for %q", errNoSendingDomain, parsed.Domain)
}

// rewriteForwardedSender gives a forwarded task an SRS reverse path and writes the reference an SRS
// return is matched against. A null reverse path stays null.
func (s *MailSigner) rewriteForwardedSender(ctx context.Context, task *corbiev1.SmtpEgressTask, acceptedAt time.Time) error {
	if task.GetSigningPolicy() != corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD {
		return nil
	}
	env := task.GetPayload().GetEnvelope()
	meta := task.GetMetadata()
	if env == nil || meta == nil {
		return errors.New("accept: forwarded task has no envelope or metadata")
	}
	ids, err := parseUUIDs(meta.GetTenantId(), meta.GetListenerId(), meta.GetTaskId())
	if err != nil {
		return fmt.Errorf("accept: forwarded task: %w", err)
	}
	tenantID, listenerID, taskID := ids[0], ids[1], ids[2]
	original := env.GetMailFrom()
	acceptedAt = acceptedAt.UTC()
	mailFrom, tokenHash, err := s.srs.ForwardOpaque(original, tenantID.String()+"/"+taskID.String(), acceptedAt)
	if err != nil {
		return fmt.Errorf("accept: rewrite forwarded reverse path with SRS: %w", err)
	}
	if len(tokenHash) > 0 {
		failure := task.GetInboundFailureContext()
		if _, err := s.store.UpsertForwardingSRSRef(ctx, db.UpsertForwardingSRSRefParams{
			TokenHash:          tokenHash,
			TenantID:           tenantID,
			ListenerID:         listenerID,
			TaskID:             taskID,
			StreamType:         streamTypeLabel(meta.GetMailStreamType()),
			OriginalMailFrom:   strings.TrimSpace(original),
			SrsAddress:         mailFrom,
			ForwardRecipient:   firstRecipient(task),
			ExternalDsnAllowed: failure.GetExternalDsnAllowed(),
			DsnAuthMethod:      failure.GetAuthorization().String(),
			MessageRef:         meta.GetMessageRef(),
			ExpiresAt:          acceptedAt.Add(srs.Validity),
		}); err != nil {
			return fmt.Errorf("accept: persist forwarding SRS reference: %w", err)
		}
	}
	env.MailFrom = mailFrom
	return nil
}

func firstRecipient(task *corbiev1.SmtpEgressTask) string {
	if rcpts := task.GetPayload().GetEnvelope().GetRcptTo(); len(rcpts) > 0 {
		return strings.TrimSpace(rcpts[0].GetAddress())
	}
	return ""
}

func streamTypeLabel(streamType corbiev1.MailStreamType) string {
	switch streamType {
	case corbiev1.MailStreamType_MAIL_STREAM_TYPE_MARKETING:
		return "marketing"
	case corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL:
		return "transactional"
	case corbiev1.MailStreamType_MAIL_STREAM_TYPE_SYSTEM:
		return "system"
	default:
		return ""
	}
}

func envelopeDomain(mailFrom string) string {
	addr, err := mailaddr.ParseEnvelope(mailFrom)
	if err != nil {
		return ""
	}
	return normalizeDomain(addr.Domain)
}

func normalizeDomain(value string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(value), "."))
}

// parentDomain returns domain's parent while it still has two labels, or "".
func parentDomain(domain string) string {
	_, parent, ok := strings.Cut(domain, ".")
	if !ok || !strings.Contains(parent, ".") {
		return ""
	}
	return parent
}

func normalizeMailbox(value string) string {
	normalized, err := mailaddr.NormalizeMailbox(value)
	if err != nil {
		return ""
	}
	return normalized
}

func parseUUID(value string) uuid.UUID {
	parsed, err := uuid.Parse(strings.TrimSpace(value))
	if err != nil {
		return uuid.Nil()
	}
	return parsed
}

func parseUUIDs(values ...string) ([]uuid.UUID, error) {
	out := make([]uuid.UUID, len(values))
	for i, value := range values {
		parsed, err := uuid.Parse(strings.TrimSpace(value))
		if err != nil {
			return nil, fmt.Errorf("parse ID %q: %w", value, err)
		}
		out[i] = parsed
	}
	return out, nil
}

func pgUUID(value uuid.UUID) *uuid.UUID {
	if value == uuid.Nil() {
		return nil
	}
	return &value
}

func optionalString(value string) *string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return &value
}
