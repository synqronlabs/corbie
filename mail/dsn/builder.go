// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package dsn builds standards-shaped delivery status notifications for mail
// that Corbie accepted and later failed to forward.
package dsn

import (
	"bytes"
	"fmt"
	"net/textproto"
	"strings"
	"time"
)

// MaxReturnedContentBytes bounds how much of the original message is included
// when a DSN requests the full content instead of headers only.
const MaxReturnedContentBytes = 1 << 20

// Input carries the delivery failure identity, remote SMTP outcome, and
// original content needed to render a failure DSN. Zero arrival/attempt dates
// default to now; ReturnFull includes the body only within the size bound.
type Input struct {
	TaskID             string
	ReportingDomain    string
	OriginalMailFrom   string
	FinalRecipient     string
	OriginalRecipient  string
	OriginalEnvelopeID string
	RemoteMTA          string
	SMTPCode           int
	EnhancedStatusCode string
	Diagnostic         string
	ArrivalDate        time.Time
	AttemptDate        time.Time
	ReturnFull         bool
	RequiresSMTPUTF8   bool
	OriginalMessage    []byte
}

// Build renders a multipart failure DSN for accepted-then-undeliverable mail.
// It validates envelope identity, derives a 4xx/5xx status when absent, and
// returns headers-only content unless ReturnFull fits within the size bound.
func Build(input Input) ([]byte, error) {
	if err := validateInput(input); err != nil {
		return nil, err
	}
	input = withDefaults(input)
	boundary := "corbie-dsn-" + strings.ReplaceAll(input.TaskID, "-", "")
	types, returned := reportTypes(input)

	var out bytes.Buffer
	writeReportHeaders(&out, input, types.report, boundary)
	out.WriteString("--" + boundary + "\r\n")
	out.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	out.WriteString("Corbie accepted this message but could not deliver it to the forwarding destination.\r\n")

	out.WriteString("\r\n--" + boundary + "\r\n")
	out.WriteString("Content-Type: " + types.status + "\r\n\r\n")
	writeDeliveryStatus(&out, input)

	if len(returned) > 0 {
		out.WriteString("\r\n--" + boundary + "\r\n")
		out.WriteString("Content-Type: " + types.original + "\r\n\r\n")
		out.Write(normalizeCRLF(returned))
		if !bytes.HasSuffix(out.Bytes(), []byte("\r\n")) {
			out.WriteString("\r\n")
		}
	}
	out.WriteString("\r\n--" + boundary + "--\r\n")
	return out.Bytes(), nil
}

// withDefaults fills the dates with now and the enhanced status code from the SMTP class.
func withDefaults(input Input) Input {
	if input.ArrivalDate.IsZero() {
		input.ArrivalDate = time.Now().UTC()
	}
	if input.AttemptDate.IsZero() {
		input.AttemptDate = time.Now().UTC()
	}
	input.EnhancedStatusCode = strings.TrimSpace(input.EnhancedStatusCode)
	if input.EnhancedStatusCode == "" {
		if input.SMTPCode >= 400 && input.SMTPCode < 500 {
			input.EnhancedStatusCode = "4.0.0"
		} else {
			input.EnhancedStatusCode = "5.0.0"
		}
	}
	return input
}

// contentTypes are the report's type and the content types of its status and returned parts.
type contentTypes struct {
	report, status, original string
}

// reportTypes picks the RFC 3464 types, or the RFC 6533 global ones for SMTPUTF8 mail, and what
// the report returns: the whole original when asked and small enough, otherwise its headers.
func reportTypes(input Input) (contentTypes, []byte) {
	types := contentTypes{report: "delivery-status", status: "message/delivery-status", original: "text/rfc822-headers"}
	if input.RequiresSMTPUTF8 {
		types = contentTypes{report: "global-delivery-status", status: "message/global-delivery-status", original: "message/global-headers"}
	}
	returned := originalHeaders(input.OriginalMessage)
	if input.ReturnFull && len(input.OriginalMessage) <= MaxReturnedContentBytes {
		returned = input.OriginalMessage
		types.original = "message/rfc822"
		if input.RequiresSMTPUTF8 {
			types.original = "message/global"
		}
	}
	return types, returned
}

// writeReportHeaders writes the report message's own header block and the blank line after it.
func writeReportHeaders(out *bytes.Buffer, input Input, reportType, boundary string) {
	writeHeader(out, "From", "Mail Delivery Subsystem <mailer-daemon@"+input.ReportingDomain+">")
	writeHeader(out, "To", input.OriginalMailFrom)
	writeHeader(out, "Subject", "Delivery Status Notification (Failure)")
	writeHeader(out, "Date", input.AttemptDate.UTC().Format(time.RFC1123Z))
	writeHeader(out, "Message-ID", "<"+input.TaskID+"@"+input.ReportingDomain+">")
	writeHeader(out, "Auto-Submitted", "auto-replied")
	writeHeader(out, "MIME-Version", "1.0")
	writeHeader(out, "Content-Type", fmt.Sprintf("multipart/report; report-type=%s; boundary=%q", reportType, boundary))
	out.WriteString("\r\n")
}

// writeDeliveryStatus writes the per-message and per-recipient fields of the status part.
func writeDeliveryStatus(out *bytes.Buffer, input Input) {
	out.WriteString("Reporting-MTA: dns; " + cleanField(input.ReportingDomain) + "\r\n")
	if envelopeID := cleanField(input.OriginalEnvelopeID); envelopeID != "" {
		out.WriteString("Original-Envelope-ID: " + envelopeID + "\r\n")
	}
	out.WriteString("Arrival-Date: " + input.ArrivalDate.UTC().Format(time.RFC1123Z) + "\r\n")
	out.WriteString("\r\n")
	if originalRecipient := cleanField(input.OriginalRecipient); originalRecipient != "" {
		out.WriteString("Original-Recipient: " + originalRecipient + "\r\n")
	}
	out.WriteString("Final-Recipient: rfc822;" + cleanField(input.FinalRecipient) + "\r\n")
	out.WriteString("Action: failed\r\n")
	out.WriteString("Status: " + cleanField(input.EnhancedStatusCode) + "\r\n")
	if remoteMTA := cleanField(input.RemoteMTA); remoteMTA != "" {
		out.WriteString("Remote-MTA: dns; " + remoteMTA + "\r\n")
	}
	if diagnostic := diagnosticField(input.SMTPCode, input.Diagnostic); diagnostic != "" {
		out.WriteString("Diagnostic-Code: smtp; " + diagnostic + "\r\n")
	}
	out.WriteString("Last-Attempt-Date: " + input.AttemptDate.UTC().Format(time.RFC1123Z) + "\r\n")
}

func validateInput(input Input) error {
	for name, value := range map[string]string{
		"task id":            input.TaskID,
		"reporting domain":   input.ReportingDomain,
		"original mail from": input.OriginalMailFrom,
		"final recipient":    input.FinalRecipient,
	} {
		if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "\r\n") {
			return fmt.Errorf("DSN %s is invalid", name)
		}
	}
	return nil
}

func writeHeader(out *bytes.Buffer, name, value string) {
	out.WriteString(textproto.CanonicalMIMEHeaderKey(name))
	out.WriteString(": ")
	out.WriteString(cleanField(value))
	out.WriteString("\r\n")
}

func cleanField(value string) string {
	return strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(value))
}

func diagnosticField(code int, value string) string {
	value = cleanField(value)
	if code <= 0 {
		return value
	}
	if value == "" {
		return fmt.Sprintf("%d", code)
	}
	return fmt.Sprintf("%d %s", code, value)
}

func originalHeaders(raw []byte) []byte {
	raw = normalizeCRLF(raw)
	if index := bytes.Index(raw, []byte("\r\n\r\n")); index >= 0 {
		return raw[:index+2]
	}
	return raw
}

func normalizeCRLF(raw []byte) []byte {
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	raw = bytes.ReplaceAll(raw, []byte("\r"), []byte("\n"))
	return bytes.ReplaceAll(raw, []byte("\n"), []byte("\r\n"))
}
