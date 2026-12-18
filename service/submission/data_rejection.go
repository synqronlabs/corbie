// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"corbie.sh/telemetry"
)

type dataRejection struct {
	smtpError      *ravenserver.SMTPError
	cause          error
	headerBytes    int64
	bodyBytes      int64
	hasBodyBytes   bool
	reason         string
	logLevel       slog.Level
	logMessage     string
	extraLogFields []any
}

func (s *session) rejectDataMessage(ctx context.Context, span trace.Span, rejection dataRejection) error {
	includeSupportRef := submissionFailureNeedsSupportReference(rejection.reason)
	logCause := submissionRejectionLogCause(rejection.reason, rejection.cause)
	if rejection.cause != nil {
		// The cause can quote the From address, which a span must not carry; the reason is a
		// fixed label and the full cause stays in the log.
		recordSpanError(span, errors.New("message rejected: "+rejection.reason))
	}
	if span != nil {
		attrs := []attribute.KeyValue{
			attribute.String("corbie.smtp.message_outcome", "rejected"),
			attribute.String("corbie.smtp.rejection_reason", rejection.reason),
		}
		if includeSupportRef && s.transactionRef != "" {
			attrs = append(attrs, attribute.String("corbie.smtp.support_ref", s.transactionRef))
		}
		span.SetAttributes(attrs...)
	}
	if rejection.hasBodyBytes {
		span.SetAttributes(attribute.Int64("corbie.smtp.body_bytes", rejection.bodyBytes))
	}
	s.metrics.recordMessageOutcome(ctx, s.listener.StreamType, "rejected", "", false, rejection.reason)

	eventAttrs := []attribute.KeyValue{
		attribute.String("corbie.smtp.rejection_reason", rejection.reason),
		attribute.Int64("corbie.smtp.header_bytes", rejection.headerBytes),
		attribute.Int("corbie.smtp.recipient_count", len(s.to)),
	}
	if logCause != "" {
		eventAttrs = append(eventAttrs, attribute.String("corbie.smtp.validation_error", logCause))
	}
	if rejection.hasBodyBytes {
		eventAttrs = append(eventAttrs, attribute.Int64("corbie.smtp.body_bytes", rejection.bodyBytes))
	}
	s.span.AddEvent("smtp submission message rejected", trace.WithAttributes(eventAttrs...))

	logFields := telemetry.AppendHashedField([]any{
		"reason", rejection.reason,
		"cause", logCause,
		"tenant_id", s.tenantID.String(),
		"listener_id", s.listener.ID.String(),
		"session_id", s.sessionID,
		"recipient_count", len(s.to),
		"header_bytes", rejection.headerBytes,
	}, "auth_identity_hash", s.conn.AuthIdentity())
	if includeSupportRef && s.transactionRef != "" {
		logFields = append(logFields, "support_ref", s.transactionRef)
	}
	logFields = telemetry.AppendMailboxFields(logFields, "mail_from", s.from)
	if rejection.hasBodyBytes {
		logFields = append(logFields, "body_bytes", rejection.bodyBytes)
	}
	logFields = append(logFields, rejection.extraLogFields...)
	telemetry.LoggerWithTrace(s.logger, ctx).Log(ctx, rejection.logLevel, rejection.logMessage, logFields...)
	if includeSupportRef {
		return smtpErrorWithSupportReference(rejection.smtpError, s.transactionRef)
	}
	return rejection.smtpError
}

// submissionRejectionLogCause preserves operationally useful error details while
// ensuring parser errors cannot copy customer-controlled header values into logs.
func submissionRejectionLogCause(reason string, cause error) string {
	if cause == nil {
		return "none"
	}

	switch reason {
	case "bcc_processing_failed":
		return "address_list_parse_failed"
	case "invalid_headers", "invalid_message_headers", "invalid_headers_after_modification", "invalid_headers_after_message_id":
		return "header_validation_failed"
	case "invalid_body":
		return "mime_validation_failed"
	case "body_not_7bit_clean":
		return "eight_bit_data_in_7bit_mode"
	case "message_too_large":
		return "message_size_exceeds_limit"
	case "sending_domain_lookup_failed":
		type multiUnwrapper interface {
			Unwrap() []error
		}
		if wrapped, ok := cause.(multiUnwrapper); ok {
			for _, underlying := range wrapped.Unwrap() {
				if !errors.Is(underlying, errSendingDomainLookup) {
					return underlying.Error()
				}
			}
		}
		return reason
	case "listener_domain_not_granted", "sending_not_enabled", "unverified_sending_domain", "unknown_sending_domain":
		return reason
	default:
		return fmt.Sprintf("%v", cause)
	}
}

func submissionFailureNeedsSupportReference(reason string) bool {
	switch reason {
	case "sending_domain_lookup_failed",
		"bcc_processing_failed",
		"routing_evaluation_failed",
		"routing_action_failed",
		"modify_header_failed",
		"invalid_headers_after_modification",
		"message_id_generation_failed",
		"invalid_headers_after_message_id",
		"body_spool_failed",
		"body_open_failed",
		"egress_task_build_failed",
		"egress_task_publish_failed",
		"acceptance_publish_failed":
		return true
	default:
		return false
	}
}

func smtpErrorWithSupportReference(smtpErr *ravenserver.SMTPError, supportRef string) *ravenserver.SMTPError {
	if smtpErr == nil || supportRef == "" {
		return smtpErr
	}
	result := *smtpErr
	if result.Message == "" {
		result.Message = "temporary server failure"
	}
	result.Message += "; support_ref=" + supportRef
	return &result
}
