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
	if input.ArrivalDate.IsZero() {
		input.ArrivalDate = time.Now().UTC()
	}
	if input.AttemptDate.IsZero() {
		input.AttemptDate = time.Now().UTC()
	}
	status := strings.TrimSpace(input.EnhancedStatusCode)
	if status == "" {
		if input.SMTPCode >= 400 && input.SMTPCode < 500 {
			status = "4.0.0"
		} else {
			status = "5.0.0"
		}
	}
	boundary := "corbie-dsn-" + strings.ReplaceAll(input.TaskID, "-", "")
	reportType := "delivery-status"
	statusContentType := "message/delivery-status"
	originalContentType := "text/rfc822-headers"
	if input.RequiresSMTPUTF8 {
		reportType = "global-delivery-status"
		statusContentType = "message/global-delivery-status"
		originalContentType = "message/global-headers"
	}
	returned := originalHeaders(input.OriginalMessage)
	if input.ReturnFull && len(input.OriginalMessage) <= MaxReturnedContentBytes {
		returned = input.OriginalMessage
		if input.RequiresSMTPUTF8 {
			originalContentType = "message/global"
		} else {
			originalContentType = "message/rfc822"
		}
	}

	var out bytes.Buffer
	writeHeader(&out, "From", "Mail Delivery Subsystem <mailer-daemon@"+input.ReportingDomain+">")
	writeHeader(&out, "To", input.OriginalMailFrom)
	writeHeader(&out, "Subject", "Delivery Status Notification (Failure)")
	writeHeader(&out, "Date", input.AttemptDate.UTC().Format(time.RFC1123Z))
	writeHeader(&out, "Message-ID", "<"+input.TaskID+"@"+input.ReportingDomain+">")
	writeHeader(&out, "Auto-Submitted", "auto-replied")
	writeHeader(&out, "MIME-Version", "1.0")
	writeHeader(&out, "Content-Type", fmt.Sprintf("multipart/report; report-type=%s; boundary=%q", reportType, boundary))
	out.WriteString("\r\n")

	out.WriteString("--" + boundary + "\r\n")
	out.WriteString("Content-Type: text/plain; charset=utf-8\r\n\r\n")
	out.WriteString("Corbie accepted this message but could not deliver it to the forwarding destination.\r\n")

	out.WriteString("\r\n--" + boundary + "\r\n")
	out.WriteString("Content-Type: " + statusContentType + "\r\n\r\n")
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
	out.WriteString("Status: " + cleanField(status) + "\r\n")
	if remoteMTA := cleanField(input.RemoteMTA); remoteMTA != "" {
		out.WriteString("Remote-MTA: dns; " + remoteMTA + "\r\n")
	}
	if diagnostic := diagnosticField(input.SMTPCode, input.Diagnostic); diagnostic != "" {
		out.WriteString("Diagnostic-Code: smtp; " + diagnostic + "\r\n")
	}
	out.WriteString("Last-Attempt-Date: " + input.AttemptDate.UTC().Format(time.RFC1123Z) + "\r\n")

	if len(returned) > 0 {
		out.WriteString("\r\n--" + boundary + "\r\n")
		out.WriteString("Content-Type: " + originalContentType + "\r\n\r\n")
		out.Write(normalizeCRLF(returned))
		if !bytes.HasSuffix(out.Bytes(), []byte("\r\n")) {
			out.WriteString("\r\n")
		}
	}
	out.WriteString("\r\n--" + boundary + "--\r\n")
	return out.Bytes(), nil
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
