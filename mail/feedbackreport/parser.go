// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedbackreport

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	stdmail "net/mail"
	"net/textproto"
	"regexp"
	"strings"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
)

// Feedback report sources and correlation header. DSN parts come from delivery
// status notifications; ARF parts come from abuse/virus feedback reports.
const (
	SourceDSN = "dsn"
	SourceARF = "arf"

	FeedbackIDHeader = "X-Corbie-Feedback-ID"
)

var smtpStatusRE = regexp.MustCompile(`\b([245]\d\d)\b`)

// ParsedReport is the token and signal outcome of parsing one feedback
// message. Tokens correlate the report to delivery work; Signal is the first
// actionable failure or complaint, if any.
type ParsedReport struct {
	Tokens        []string
	Signal        *ParsedSignal
	DSNRecipients []DSNRecipient
}

// DSNRecipient carries the per-recipient delivery-status fields for one DSN
// block, including the SMTP status derived from its diagnostic code.
type DSNRecipient struct {
	OriginalRecipient  string
	FinalRecipient     string
	Action             string
	Status             string
	RemoteMTA          string
	DiagnosticCode     string
	SMTPStatusCode     uint32
	OriginalEnvelopeID string
}

// ParsedSignal is the normalized feedback outcome: a bounce, policy
// violation, or complaint with its source and SMTP evidence.
type ParsedSignal struct {
	Type               corbiev1.FeedbackSignalType
	Source             string
	SMTPStatusCode     uint32
	EnhancedStatusCode string
	DiagnosticText     string
}

// Parse decodes one raw DSN or ARF feedback message, extracting correlation
// tokens and the first actionable signal. Non-multipart input yields tokens
// only; malformed structure returns an error.
func Parse(raw []byte) (ParsedReport, error) {
	msg, err := stdmail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return ParsedReport{}, fmt.Errorf("read feedback message: %w", err)
	}
	out := ParsedReport{Tokens: tokensFromHeader(msg.Header)}
	contentType := msg.Header.Get("Content-Type")
	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return out, fmt.Errorf("parse content-type: %w", err)
	}
	if !strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		return out, nil
	}
	boundary := strings.TrimSpace(params["boundary"])
	if boundary == "" {
		return out, fmt.Errorf("multipart feedback report missing boundary")
	}
	if err := out.readParts(multipart.NewReader(msg.Body, boundary)); err != nil {
		return out, err
	}
	out.Tokens = uniqueTokens(out.Tokens)
	return out, nil
}

// readParts adds what each part of a multipart report says: signals and recipients from delivery
// status and feedback-report parts, tokens from them and from returned messages and headers.
func (out *ParsedReport) readParts(mr *multipart.Reader) error {
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read feedback report part: %w", err)
		}
		partMediaType, _, _ := mime.ParseMediaType(part.Header.Get("Content-Type"))
		body, err := io.ReadAll(part)
		if err != nil {
			return fmt.Errorf("read feedback report part body: %w", err)
		}
		out.addPart(strings.ToLower(strings.TrimSpace(partMediaType)), body)
	}
}

// addPart records one part's contribution. The first signal any part gives is the report's.
func (out *ParsedReport) addPart(mediaType string, body []byte) {
	switch mediaType {
	case "message/delivery-status", "message/global-delivery-status":
		signal, tokens, recipients := parseDeliveryStatus(body)
		out.Tokens = append(out.Tokens, tokens...)
		out.DSNRecipients = append(out.DSNRecipients, recipients...)
		out.keepFirstSignal(signal)
	case "message/feedback-report":
		out.keepFirstSignal(parseFeedbackReport(body))
	case "message/rfc822", "text/rfc822-headers", "message/global", "message/global-headers":
		out.Tokens = append(out.Tokens, tokensFromRawHeaders(body)...)
	}
}

func (out *ParsedReport) keepFirstSignal(signal *ParsedSignal) {
	if out.Signal == nil && signal != nil {
		out.Signal = signal
	}
}

func parseDeliveryStatus(raw []byte) (*ParsedSignal, []string, []DSNRecipient) {
	blocks := splitHeaderBlocks(raw)
	if len(blocks) == 0 {
		return nil, nil, nil
	}
	var tokens []string
	var selected *ParsedSignal
	var recipients []DSNRecipient
	originalEnvelopeID := ""
	for _, block := range blocks {
		h := parseMIMEHeaderBlock(block)
		tokens = append(tokens, tokenFromEnvelopeID(h.Get("Original-Envelope-Id"))...)
		if value := strings.TrimSpace(h.Get("Original-Envelope-Id")); value != "" {
			originalEnvelopeID = value
		}
		action := strings.ToLower(strings.TrimSpace(h.Get("Action")))
		status := strings.TrimSpace(h.Get("Status"))
		diagnostic := strings.TrimSpace(h.Get("Diagnostic-Code"))
		finalRecipient := strings.TrimSpace(h.Get("Final-Recipient"))
		if finalRecipient != "" {
			recipients = append(recipients, DSNRecipient{
				OriginalRecipient:  strings.TrimSpace(h.Get("Original-Recipient")),
				FinalRecipient:     finalRecipient,
				Action:             action,
				Status:             status,
				RemoteMTA:          strings.TrimSpace(h.Get("Remote-MTA")),
				DiagnosticCode:     diagnostic,
				SMTPStatusCode:     smtpStatus(diagnostic),
				OriginalEnvelopeID: originalEnvelopeID,
			})
		}
		if selected != nil || !isFailedDSN(action, status, diagnostic) {
			continue
		}
		signalType := corbiev1.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_HARD_BOUNCE
		if strings.HasPrefix(status, "5.7.") {
			signalType = corbiev1.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_POLICY_VIOLATION
		}
		selected = &ParsedSignal{
			Type:               signalType,
			Source:             SourceDSN,
			SMTPStatusCode:     smtpStatus(diagnostic),
			EnhancedStatusCode: status,
			DiagnosticText:     truncateDiagnostic(diagnostic),
		}
	}
	return selected, tokens, recipients
}

func parseFeedbackReport(raw []byte) *ParsedSignal {
	h := parseMIMEHeaderBlock(raw)
	switch strings.ToLower(strings.TrimSpace(h.Get("Feedback-Type"))) {
	case "abuse", "fraud":
		return &ParsedSignal{Type: corbiev1.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_SPAM_COMPLAINT, Source: SourceARF}
	case "virus":
		return &ParsedSignal{Type: corbiev1.FeedbackSignalType_FEEDBACK_SIGNAL_TYPE_POLICY_VIOLATION, Source: SourceARF}
	default:
		return nil
	}
}

func isFailedDSN(action, status, diagnostic string) bool {
	if action == "failed" {
		return true
	}
	if strings.HasPrefix(status, "5.") {
		return true
	}
	code := smtpStatus(diagnostic)
	return code >= 500 && code < 600
}

func smtpStatus(value string) uint32 {
	match := smtpStatusRE.FindStringSubmatch(value)
	if len(match) != 2 {
		return 0
	}
	var code uint32
	for _, ch := range match[1] {
		code = code*10 + uint32(ch-'0') // #nosec G115 -- ch is an ASCII digit
	}
	return code
}

func splitHeaderBlocks(raw []byte) [][]byte {
	raw = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil
	}
	parts := bytes.Split(raw, []byte("\n\n"))
	out := make([][]byte, 0, len(parts))
	for _, part := range parts {
		part = bytes.TrimSpace(part)
		if len(part) > 0 {
			out = append(out, part)
		}
	}
	return out
}

func parseMIMEHeaderBlock(raw []byte) textproto.MIMEHeader {
	reader := textproto.NewReader(bufio.NewReader(bytes.NewReader(append(raw, '\n', '\n'))))
	h, err := reader.ReadMIMEHeader()
	if err != nil {
		return textproto.MIMEHeader{}
	}
	return h
}

func tokensFromRawHeaders(raw []byte) []string {
	msg, err := stdmail.ReadMessage(bytes.NewReader(append(raw, '\r', '\n', '\r', '\n')))
	if err != nil {
		return nil
	}
	return tokensFromHeader(msg.Header)
}

func tokensFromHeader(header stdmail.Header) []string {
	var out []string
	out = append(out, tokenFromHeaderValue(header.Get(FeedbackIDHeader))...)
	out = append(out, tokenFromHeaderValue(header.Get("Original-Envelope-Id"))...)
	return uniqueTokens(out)
}

func tokenFromEnvelopeID(value string) []string {
	return tokenFromHeaderValue(value)
}

func tokenFromHeaderValue(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	value = strings.Trim(value, "<>")
	value = strings.TrimPrefix(value, "corbie.")
	if strings.Contains(value, "@") {
		local, _, _ := strings.Cut(value, "@")
		if strings.HasPrefix(strings.ToLower(local), "b+") {
			value = local[2:]
		}
	}
	if value == "" {
		return nil
	}
	return []string{value}
}

func uniqueTokens(values []string) []string {
	out := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func truncateDiagnostic(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= 1024 {
		return value
	}
	return value[:1024]
}
