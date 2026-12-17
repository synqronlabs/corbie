// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// RecordSpanError records err on span and marks the span failed. RecordError alone only adds an
// event and leaves the status unset, which trace backends and span-derived metrics count as
// success, so every failure that ends an operation goes through here. A nil err does nothing.
func RecordSpanError(span trace.Span, err error) {
	if span == nil || err == nil {
		return
	}
	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())
}

// MailboxSpanAttributes returns the span attributes for a mailbox under prefix: a stable hash
// (prefix+"_hash") and the domain (prefix+"_domain"), the same pair logs carry through
// AppendMailboxFields. Spans never carry the address itself.
func MailboxSpanAttributes(prefix, mailbox string) []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, 2)
	if hashed := HashLogValue(mailbox); hashed != "" {
		attrs = append(attrs, attribute.String(prefix+"_hash", hashed))
	}
	if domain := MailboxDomain(mailbox); domain != "" {
		attrs = append(attrs, attribute.String(prefix+"_domain", domain))
	}
	return attrs
}
