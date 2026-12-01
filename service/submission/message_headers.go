package submission

import (
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/synqronlabs/raven/mail"

	"corbie.sh/mail/mailaddr"
)

const (
	messageIDHeader        = "Message-ID"
	submissionMessageIDHdr = "X-Corbie-ID"
	originalMessageIDHdr   = "X-Corbie-Original-Message-ID"
	bccHeader              = "Bcc"
	defaultMessageIDDomain = "localhost"
)

type headerPlan struct {
	headerBlock         []byte
	submissionMessageID string
	finalMessageID      string
	originalMessageID   string
	multipleRecipients  bool
}

type invalidSubmissionHeadersError struct {
	cause error
}

// Error implements the error interface and reports the operation failure.
func (e invalidSubmissionHeadersError) Error() string {
	if e.cause == nil {
		return "invalid submission headers"
	}
	return e.cause.Error()
}

// Unwrap returns the underlying cause of the operation failure.
func (e invalidSubmissionHeadersError) Unwrap() error {
	return e.cause
}

var reservedHeaders = map[string]struct{}{
	"dkim-signature":             {},
	"authentication-results":     {},
	"arc-seal":                   {},
	"arc-message-signature":      {},
	"arc-authentication-results": {},
	"received-spf":               {},
	"vbr-info":                   {},
	"return-path":                {},
	"delivered-to":               {},
	"envelope-to":                {},
	"x-envelope-to":              {},
	"x-spam-status":              {},
	"x-spam-flag":                {},
	"x-spam-level":               {},
	"x-spam-score":               {},
	"x-virus-status":             {},
	"x-virus-scanned":            {},
}

func stripBccHeaders(headers *mail.Headers, recipients []string) ([]string, int, error) {
	if headers == nil {
		return nil, 0, fmt.Errorf("message headers are nil")
	}

	updatedRecipients := append([]string(nil), recipients...)
	seenRecipients := make(map[string]struct{}, len(updatedRecipients))
	for _, recipient := range updatedRecipients {
		seenRecipients[recipient] = struct{}{}
	}

	filteredHeaders := (*headers)[:0]
	bccRecipientCount := 0
	bccHeaderSeen := false
	for _, header := range *headers {
		if !strings.EqualFold(header.Name, bccHeader) {
			filteredHeaders = append(filteredHeaders, header)
			continue
		}
		bccHeaderSeen = true

		bccRecipients, err := parseBccRecipients(header.Value)
		if err != nil {
			return nil, 0, fmt.Errorf("parse %s header: %w", bccHeader, err)
		}
		for _, recipient := range bccRecipients {
			if _, exists := seenRecipients[recipient]; exists {
				continue
			}
			seenRecipients[recipient] = struct{}{}
			updatedRecipients = append(updatedRecipients, recipient)
			bccRecipientCount++
		}
	}
	if bccHeaderSeen && !hasDestinationHeader(filteredHeaders) {
		filteredHeaders = append(filteredHeaders, mail.Header{Name: bccHeader, Value: ""})
	}

	*headers = filteredHeaders
	return updatedRecipients, bccRecipientCount, nil
}

func hasDestinationHeader(headers mail.Headers) bool {
	for _, header := range headers {
		switch {
		case strings.EqualFold(header.Name, "To"):
			return true
		case strings.EqualFold(header.Name, "Cc"):
			return true
		case strings.EqualFold(header.Name, bccHeader):
			return true
		}
	}
	return false
}

func parseBccRecipients(value string) ([]string, error) {
	pos, ok := skipCFWS(value, 0)
	if ok && pos == len(value) {
		return nil, nil
	}

	parsedAddresses, err := mailaddr.ParseAddressList(value)
	if err != nil {
		return nil, err
	}

	recipients := make([]string, 0, len(parsedAddresses))
	for _, address := range parsedAddresses {
		recipients = append(recipients, address.String())
	}
	return recipients, nil
}

func skipCFWS(value string, pos int) (int, bool) {
	for {
		start := pos
		for pos < len(value) && isWSP(value[pos]) {
			pos++
		}
		if pos < len(value) && value[pos] == '(' {
			next, ok := consumeSubmissionComment(value, pos)
			if !ok {
				return 0, false
			}
			pos = next
			continue
		}
		if pos == start {
			return pos, true
		}
	}
}

func consumeSubmissionComment(value string, pos int) (int, bool) {
	if pos >= len(value) || value[pos] != '(' {
		return 0, false
	}

	depth := 0
	for pos < len(value) {
		switch value[pos] {
		case '(':
			depth++
			pos++
		case ')':
			depth--
			pos++
			if depth == 0 {
				return pos, true
			}
		case '\\':
			pos++
			if pos >= len(value) || value[pos] == '\r' || value[pos] == '\n' || value[pos] == 0 {
				return 0, false
			}
			pos++
		default:
			if value[pos] == '\r' || value[pos] == '\n' || isHeaderControlChar(value[pos]) {
				return 0, false
			}
			pos++
		}
	}

	return 0, false
}

func isHeaderControlChar(value byte) bool {
	return (value < 32 && value != '\t') || value == 127
}

func isWSP(value byte) bool {
	return value == ' ' || value == '\t'
}

func prepareHeaders(headers *mail.Headers, domain string, recipientCount int) (headerPlan, error) {
	if headers == nil {
		return headerPlan{}, fmt.Errorf("message headers are nil")
	}
	if recipientCount <= 0 {
		return headerPlan{}, fmt.Errorf("recipient count must be positive")
	}

	filteredHeaders, originalMessageID := filterIdentityHeaders(*headers)
	plan := headerPlan{
		originalMessageID:  originalMessageID,
		multipleRecipients: recipientCount > 1,
	}

	if recipientCount == 1 {
		finalMessageID := strings.TrimSpace(originalMessageID)
		if finalMessageID == "" {
			generatedMessageID, err := generateMessageID(domain)
			if err != nil {
				return headerPlan{}, err
			}
			finalMessageID = generatedMessageID
		}
		filteredHeaders = append(filteredHeaders,
			mail.Header{Name: submissionMessageIDHdr, Value: finalMessageID},
			mail.Header{Name: messageIDHeader, Value: finalMessageID},
		)
		*headers = filteredHeaders
		plan.headerBlock = filteredHeaders.ToRaw()
		plan.submissionMessageID = finalMessageID
		plan.finalMessageID = finalMessageID
		return plan, nil
	}

	acceptedMessageID, err := generateMessageID(domain)
	if err != nil {
		return headerPlan{}, err
	}
	filteredHeaders = append(filteredHeaders, mail.Header{Name: submissionMessageIDHdr, Value: acceptedMessageID})
	if originalMessageID != "" {
		filteredHeaders = append(filteredHeaders, mail.Header{Name: originalMessageIDHdr, Value: originalMessageID})
	}
	*headers = filteredHeaders
	plan.headerBlock = filteredHeaders.ToRaw()
	plan.submissionMessageID = acceptedMessageID
	return plan, nil
}

func (p headerPlan) buildTaskHeaderBlock(domain string) ([]byte, string, error) {
	if len(p.headerBlock) == 0 {
		return nil, "", fmt.Errorf("submission header block is empty")
	}
	if !p.multipleRecipients {
		return append([]byte(nil), p.headerBlock...), p.finalMessageID, nil
	}

	messageID, err := generateMessageID(domain)
	if err != nil {
		return nil, "", err
	}
	headerBlock := append([]byte(nil), p.headerBlock...)
	headerBlock = append(headerBlock, []byte(messageIDHeader+": "+messageID+"\r\n")...)
	if err := validateSubmissionHeaders(mail.ParseHeaders(headerBlock)); err != nil {
		return nil, "", err
	}
	return headerBlock, messageID, nil
}

// recipientHeaders returns the headers one recipient's copy adds to the shared copy: its own
// Message-ID when the message has several recipients, or nothing, because a message with one
// recipient carries its Message-ID in the shared copy. The result is complete header lines.
func (p headerPlan) recipientHeaders(domain string) (string, error) {
	if len(p.headerBlock) == 0 {
		return "", fmt.Errorf("submission header block is empty")
	}
	if !p.multipleRecipients {
		return "", nil
	}
	messageID, err := generateMessageID(domain)
	if err != nil {
		return "", err
	}
	line := messageIDHeader + ": " + messageID + "\r\n"
	headerBlock := append(append([]byte(nil), p.headerBlock...), line...)
	if err := validateSubmissionHeaders(mail.ParseHeaders(headerBlock)); err != nil {
		return "", err
	}
	return line, nil
}

func filterIdentityHeaders(headers mail.Headers) (mail.Headers, string) {
	filteredHeaders := make(mail.Headers, 0, len(headers)+2)
	originalMessageID := ""
	for _, header := range headers {
		switch {
		case strings.EqualFold(header.Name, messageIDHeader):
			if originalMessageID == "" {
				originalMessageID = header.Value
			}
		case strings.EqualFold(header.Name, submissionMessageIDHdr):
			continue
		case strings.EqualFold(header.Name, originalMessageIDHdr):
			continue
		default:
			filteredHeaders = append(filteredHeaders, header)
		}
	}
	return filteredHeaders, strings.TrimSpace(originalMessageID)
}

func generateMessageID(domain string) (string, error) {
	messageUUID, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("generating submission message identifier: %w", err)
	}
	return formatMessageID(messageUUID, domain), nil
}

func ensureMessageIDHeaders(headers *mail.Headers, domain string) (string, error) {
	if headers == nil {
		return "", fmt.Errorf("message headers are nil")
	}

	filteredHeaders, originalMessageID := filterIdentityHeaders(*headers)

	finalMessageID := strings.TrimSpace(originalMessageID)
	if finalMessageID == "" {
		var err error
		finalMessageID, err = generateMessageID(domain)
		if err != nil {
			return "", err
		}
	}

	filteredHeaders = append(filteredHeaders,
		mail.Header{Name: submissionMessageIDHdr, Value: finalMessageID},
		mail.Header{Name: messageIDHeader, Value: finalMessageID},
	)
	*headers = filteredHeaders
	return finalMessageID, nil
}

func validateSubmissionHeaders(headers mail.Headers) error {
	if err := headers.Validate(); err != nil {
		return invalidSubmissionHeadersError{cause: err}
	}
	for _, header := range headers {
		switch {
		case strings.EqualFold(header.Name, messageIDHeader):
			if err := validateMessageIDHeaderValue(header.Name, header.Value); err != nil {
				return invalidSubmissionHeadersError{cause: err}
			}
		case strings.EqualFold(header.Name, submissionMessageIDHdr):
			if err := validateMessageIDHeaderValue(header.Name, header.Value); err != nil {
				return invalidSubmissionHeadersError{cause: err}
			}
		case strings.EqualFold(header.Name, originalMessageIDHdr):
			if err := validateMessageIDHeaderValue(header.Name, header.Value); err != nil {
				return invalidSubmissionHeadersError{cause: err}
			}
		}
	}
	return nil
}

func validateMessageIDHeaderValue(name, value string) error {
	trimmed := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmed, "<") || !strings.HasSuffix(trimmed, ">") {
		return fmt.Errorf("%s header must be enclosed in angle brackets", name)
	}

	addrSpec := trimmed[1 : len(trimmed)-1]
	if _, err := mailaddr.ParseEnvelope(addrSpec); err != nil {
		return fmt.Errorf("%s header: %w", name, err)
	}
	return nil
}

func invalidSubmissionHeaderCause(err error) error {
	var invalidErr invalidSubmissionHeadersError
	if errors.As(err, &invalidErr) && invalidErr.cause != nil {
		return invalidErr.cause
	}
	return err
}

func stripReservedHeaders(headers *mail.Headers) {
	if headers == nil {
		return
	}

	filteredHeaders := (*headers)[:0]
	keptReceived := false
	for _, header := range *headers {
		canonicalName := strings.ToLower(header.Name)
		if canonicalName == "received" {
			if keptReceived {
				continue
			}
			keptReceived = true
			filteredHeaders = append(filteredHeaders, header)
			continue
		}
		if _, blocked := reservedHeaders[canonicalName]; blocked {
			continue
		}
		filteredHeaders = append(filteredHeaders, header)
	}

	*headers = filteredHeaders
}

// applyHeaderOperations applies a sequence of validated MODIFY_HEADER
// operations to headers in place.
func applyHeaderOperations(headers *mail.Headers, ops []modifyHeaderOperation) error {
	if headers == nil {
		return fmt.Errorf("message headers are nil")
	}
	for _, op := range ops {
		switch op.Op {
		case "append":
			*headers = append(*headers, mail.Header{Name: op.Header, Value: op.Value})
		case "set":
			newHeaders := make(mail.Headers, 0, len(*headers))
			for _, h := range *headers {
				if !strings.EqualFold(h.Name, op.Header) {
					newHeaders = append(newHeaders, h)
				}
			}
			newHeaders = append(newHeaders, mail.Header{Name: op.Header, Value: op.Value})
			*headers = newHeaders
		case "remove":
			newHeaders := make(mail.Headers, 0, len(*headers))
			for _, h := range *headers {
				if !strings.EqualFold(h.Name, op.Header) {
					newHeaders = append(newHeaders, h)
				}
			}
			*headers = newHeaders
		}
	}
	return nil
}

func formatMessageID(messageUUID uuid.UUID, domain string) string {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		domain = defaultMessageIDDomain
	}
	return fmt.Sprintf("<%s@%s>", messageUUID.String(), domain)
}
