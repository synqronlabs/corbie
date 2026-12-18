// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/mailaddr"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// rcptOptions copies the client's recipient options; a nil is the zero value.
func rcptOptions(opts *ravenserver.RcptOptions) ravenserver.RcptOptions {
	if opts == nil {
		return ravenserver.RcptOptions{}
	}
	return *opts
}

// rejectInvalidRecipient answers an address raven could not parse, counting the
// rejection separately when a rate limiter is active.
func (s *session) rejectInvalidRecipient(ctx context.Context, span trace.Span, to string, parseErr error) (string, error) {
	if limitErr := s.applyRateLimit(ctx, []rateLimitBucket{sourceRateLimitBucket(s.limitCfg, s.sourceIP(), "invalid_recipient", 0)}); limitErr != nil {
		return s.rcptRateLimitRejection(ctx, span, "rate_limited_invalid_recipient", limitErr)
	}
	rejectedErr := &ravenserver.SMTPError{
		Code:         553,
		EnhancedCode: ravenserver.EnhancedCode{5, 1, 3},
		Message:      "invalid recipient address",
	}
	recordSpanError(span, parseErr)
	telemetry.LoggerWithTrace(s.logger, ctx).Debug(
		"rejected smtp mta recipient",
		telemetry.AppendMailboxFields([]any{
			"reason", "invalid_recipient_syntax",
			"err", parseErr,
		}, "recipient", to)...,
	)
	return "invalid_recipient_syntax", rejectedErr
}

// acceptSRSReturn accepts a forwarding return address. handled is false when the
// recipient is not one, so Rcpt keeps looking.
func (s *session) acceptSRSReturn(ctx context.Context, span trace.Span, to, routeDomain string, opts *ravenserver.RcptOptions) (reason string, handled bool, err error) {
	if s.forwardingSRS == nil || !strings.EqualFold(routeDomain, s.forwardingDomain) {
		return "", false, nil
	}
	if strings.TrimSpace(s.mailFrom) != "" && strings.TrimSpace(s.mailFrom) != "<>" {
		return "srs_return_non_null_sender", true, &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 7, 1}, Message: "SRS return messages require a null reverse path"}
	}
	if len(s.acceptedRecipients) > 0 {
		return "mixed_srs_return_recipients", true, &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "SRS return recipients cannot be mixed with other recipients"}
	}
	ref, reason, err := s.resolveSRSReturn(ctx, span, to)
	if err != nil {
		return reason, true, err
	}
	if err := s.checkTenantSuspension(ctx, ref.TenantID); err != nil {
		recordSpanError(span, err)
		return "tenant_suspended", true, err
	}
	if err := s.checkRecipientLimit(); err != nil {
		recordSpanError(span, err)
		return "recipient_limit_exceeded", true, err
	}
	if err := s.reserveAcceptedRecipient(ctx, ref.TenantID, ref.ListenerID); err != nil {
		reason, rejectErr := s.rcptRateLimitRejection(ctx, span, "rate_limited", err)
		return reason, true, rejectErr
	}
	s.acceptedRecipients = append(s.acceptedRecipients, acceptedRecipient{
		address:   to,
		options:   rcptOptions(opts),
		srsReturn: &ref,
	})
	s.startSPFPrefetch()
	return "srs_return_recipient", true, nil
}

// resolveSRSReturn validates the return token and finds the forwarding ref it
// names.
func (s *session) resolveSRSReturn(ctx context.Context, span trace.Span, to string) (db.ForwardingSrsRef, string, error) {
	tokenHash, validateErr := s.forwardingSRS.ValidateOpaque(to, time.Now().UTC())
	if validateErr != nil {
		return db.ForwardingSrsRef{}, "invalid_srs_return_recipient", &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 1, 1}, Message: "invalid or expired SRS return recipient"}
	}
	ref, lookupErr := s.routes.GetForwardingSRSRefByTokenHash(ctx, tokenHash)
	if lookupErr != nil {
		if errors.Is(lookupErr, pgx.ErrNoRows) {
			return db.ForwardingSrsRef{}, "unknown_srs_return_recipient", &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 1, 1}, Message: "invalid or expired SRS return recipient"}
		}
		wrappedErr := fmt.Errorf("look up forwarding SRS reference: %w", lookupErr)
		recordSpanError(span, wrappedErr)
		// The return address carries the SRS token, so only its domain is logged.
		telemetry.LoggerWithTrace(s.logger, ctx).Error(
			"failed to resolve smtp mta SRS return recipient; answered with a temporary failure",
			"reason", "srs_return_lookup_failed",
			"recipient_domain", telemetry.MailboxDomain(to),
			"err", wrappedErr,
		)
		return db.ForwardingSrsRef{}, "srs_return_lookup_failed", &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to resolve SRS return recipient"}
	}
	if !strings.EqualFold(strings.TrimSpace(ref.SrsAddress), strings.TrimSpace(to)) {
		return db.ForwardingSrsRef{}, "srs_return_address_mismatch", &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 1, 1}, Message: "invalid or expired SRS return recipient"}
	}
	if _, parseErr := mailaddr.ParseEnvelope(ref.OriginalMailFrom); parseErr != nil {
		recordSpanError(span, parseErr)
		return db.ForwardingSrsRef{}, "invalid_srs_return_target", &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to resolve SRS return recipient"}
	}
	return ref, "", nil
}

// acceptFeedback accepts a feedback report delivered by token or to the
// configured feedback mailbox. handled is false when the recipient is neither.
func (s *session) acceptFeedback(ctx context.Context, span trace.Span, to, localPart, routeDomain string, opts *ravenserver.RcptOptions) (reason string, handled bool, err error) {
	token := feedbacktoken.DeliveryTokenFromAddress(to)
	if token != "" {
		if s.hasNormalRecipients() {
			return "mixed_feedback_recipients", true, &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "feedback recipients cannot be mixed with normal recipients"}
		}
		ref, found, lookupErr := s.feedbackDeliveryRef(ctx, span, to, token)
		if lookupErr != nil {
			return "feedback_token_lookup_failed", true, lookupErr
		}
		if found {
			return s.acceptFeedbackToken(span, to, token, ref.BounceAddress, opts)
		}
	}
	if !s.isConfiguredFeedbackRecipient(localPart, routeDomain) {
		return "", false, nil
	}
	if s.hasNormalRecipients() {
		return "mixed_feedback_recipients", true, &ravenserver.SMTPError{Code: 503, EnhancedCode: ravenserver.EnhancedCode{5, 5, 1}, Message: "feedback recipients cannot be mixed with normal recipients"}
	}
	if err := s.checkRecipientLimit(); err != nil {
		recordSpanError(span, err)
		return "recipient_limit_exceeded", true, err
	}
	s.acceptedRecipients = append(s.acceptedRecipients, acceptedRecipient{
		address:  to,
		options:  rcptOptions(opts),
		feedback: true,
	})
	return "feedback_report_recipient", true, nil
}

// feedbackDeliveryRef finds the delivery reference a feedback token names. found is false for a
// token Corbie did not mint or no longer keeps, which is then treated as any other recipient. A
// failed lookup is logged and answered with a temporary failure, so the report is retried rather
// than refused or routed as ordinary mail.
func (s *session) feedbackDeliveryRef(ctx context.Context, span trace.Span, to, token string) (db.FeedbackDeliveryRef, bool, error) {
	ref, err := s.routes.GetFeedbackDeliveryRefByTokenHash(ctx, feedbacktoken.DeliveryTokenHash(token))
	if errors.Is(err, pgx.ErrNoRows) {
		return db.FeedbackDeliveryRef{}, false, nil
	}
	if err != nil {
		wrappedErr := fmt.Errorf("look up feedback delivery reference: %w", err)
		recordSpanError(span, wrappedErr)
		// The recipient carries the feedback token, so only its domain is logged.
		telemetry.LoggerWithTrace(s.logger, ctx).Error(
			"failed to resolve smtp mta feedback recipient; answered with a temporary failure",
			"reason", "feedback_token_lookup_failed",
			"recipient_domain", telemetry.MailboxDomain(to),
			"err", wrappedErr,
		)
		return db.FeedbackDeliveryRef{}, false, &ravenserver.SMTPError{Code: 451, EnhancedCode: ravenserver.EnhancedCode{4, 3, 0}, Message: "unable to resolve feedback recipient"}
	}
	return ref, true, nil
}

// acceptFeedbackToken accepts a feedback report whose address carries a delivery
// token.
func (s *session) acceptFeedbackToken(span trace.Span, to, token, bounceAddress string, opts *ravenserver.RcptOptions) (string, bool, error) {
	if !matchesFeedbackDeliveryAddress(to, bounceAddress) {
		return "feedback_token_address_mismatch", true, &ravenserver.SMTPError{Code: 550, EnhancedCode: ravenserver.EnhancedCode{5, 1, 1}, Message: "invalid or expired feedback recipient"}
	}
	if err := s.checkRecipientLimit(); err != nil {
		recordSpanError(span, err)
		return "recipient_limit_exceeded", true, err
	}
	s.acceptedRecipients = append(s.acceptedRecipients, acceptedRecipient{
		address:       to,
		options:       rcptOptions(opts),
		feedback:      true,
		feedbackToken: token,
	})
	return "feedback_token_recipient", true, nil
}

// acceptRoutedRecipient accepts an ordinary recipient after resolving its
// inbound route.
func (s *session) acceptRoutedRecipient(ctx context.Context, span trace.Span, to, routeDomain string, opts *ravenserver.RcptOptions) (string, error) {
	route, err := s.routes.GetInboundRouteByDomain(ctx, routeDomain)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return s.rejectUnservedRoute(ctx, span, to, routeDomain)
		}
		commandReason := "route_lookup_failed"
		wrappedErr := fmt.Errorf("lookup inbound route for %q: %w", routeDomain, err)
		recordSpanError(span, wrappedErr)
		telemetry.LoggerWithTrace(s.logger, ctx).Error(
			"failed to resolve smtp mta route",
			telemetry.AppendMailboxFields([]any{
				"route_domain", routeDomain,
				"err", wrappedErr,
			}, "recipient", to)...,
		)
		return commandReason, &ravenserver.SMTPError{
			Code:         451,
			EnhancedCode: ravenserver.EnhancedCode{4, 3, 0},
			Message:      "unable to resolve recipient route",
		}
	}
	if route.IsVerified == nil || !*route.IsVerified {
		return s.rejectUnservedRoute(ctx, span, to, routeDomain)
	}
	if err := s.checkTenantSuspension(ctx, route.TenantID); err != nil {
		recordSpanError(span, err)
		return "tenant_suspended", err
	}
	if err := s.checkRecipientLimit(); err != nil {
		recordSpanError(span, err)
		return "recipient_limit_exceeded", err
	}
	if err := s.reserveAcceptedRecipient(ctx, route.TenantID, route.MtaListenerID); err != nil {
		return s.rcptRateLimitRejection(ctx, span, "rate_limited", err)
	}
	s.acceptedRecipients = append(s.acceptedRecipients, acceptedRecipient{
		address: to,
		options: rcptOptions(opts),
		route:   route,
	})
	s.startSPFPrefetch()
	span.SetAttributes(
		attribute.String("corbie.smtp.tenant_id", route.TenantID.String()),
		attribute.String("corbie.smtp.listener_id", route.MtaListenerID.String()),
		attribute.String("corbie.smtp.route_domain", route.DomainName),
	)
	telemetry.LoggerWithTrace(s.logger, ctx).Debug(
		"smtp recipient accepted",
		"route_domain", route.DomainName,
		"tenant_id", route.TenantID.String(),
		"listener_id", route.MtaListenerID.String(),
		"recipient_count", len(s.acceptedRecipients),
	)
	return "", nil
}

// rejectUnservedRoute answers a domain this deployment does not serve.
func (s *session) rejectUnservedRoute(ctx context.Context, span trace.Span, to, routeDomain string) (string, error) {
	if limitErr := s.applyRateLimit(ctx, []rateLimitBucket{sourceRateLimitBucket(s.limitCfg, s.sourceIP(), "invalid_recipient", 0)}); limitErr != nil {
		return s.rcptRateLimitRejection(ctx, span, "rate_limited_invalid_recipient", limitErr)
	}
	rejectedErr := &ravenserver.SMTPError{
		Code:         550,
		EnhancedCode: ravenserver.EnhancedCode{5, 1, 1},
		Message:      "recipient domain not served here",
	}
	telemetry.LoggerWithTrace(s.logger, ctx).Debug(
		"rejected smtp mta recipient",
		telemetry.AppendMailboxFields([]any{
			"route_domain", routeDomain,
			"reason", "unknown_route_domain",
		}, "recipient", to)...,
	)
	return "unknown_route_domain", rejectedErr
}
