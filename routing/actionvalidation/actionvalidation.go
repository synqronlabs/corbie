// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package actionvalidation

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/textproto"
	"regexp"
	"strconv"
	"strings"

	"corbie.sh/mail/autoreplytmpl"

	"uuid"

	"corbie.sh/mail/mailaddr"
	"corbie.sh/store/objectkey"
)

const (
	// DefaultRejectSMTPStatusCode is the fallback SMTP status for REJECT actions.
	DefaultRejectSMTPStatusCode = 550
	// DefaultRejectEnhancedStatusCode is the fallback enhanced status for REJECT actions.
	DefaultRejectEnhancedStatusCode = "5.7.1"
	// DefaultRejectMessage is the fallback reply text for REJECT actions.
	DefaultRejectMessage = "message rejected by Corbie policy"
)

var resourceRefPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// DeliverDedicatedPayload selects a tenant-leased dedicated IP pool.
type DeliverDedicatedPayload struct {
	PoolID string `json:"pool_id"`
}

// DeliverPayload has no runtime options for shared-pool delivery.
type DeliverPayload struct {
	// SharedPools is set by an explicit corbie.deliver:shared(): the task goes to a shared pool
	// even when the workspace leases one. The listener default leaves it unset, so a leasing
	// workspace's mail stays on its leased pools.
	SharedPools bool `json:"shared_pools,omitempty"`
}

// SmarthostRelayPayload selects a tenant relay and optional dedicated source pool.
type SmarthostRelayPayload struct {
	RelayRef string `json:"relay_ref"`
	PoolID   string `json:"pool_id,omitempty"`
}

// DropPayload carries optional audit context for a terminal discard.
type DropPayload struct {
	AuditReason string `json:"audit_reason"`
}

// RejectPayload carries the SMTP response and audit context for a rejection.
type RejectPayload struct {
	SMTPStatusCode     int    `json:"smtp_status_code"`
	EnhancedStatusCode string `json:"enhanced_status_code"`
	Message            string `json:"message"`
	AuditReason        string `json:"audit_reason"`
}

// ModifyHeaderOperation describes one validated header append, set, or remove.
type ModifyHeaderOperation struct {
	Op     string `json:"op"`
	Header string `json:"header"`
	Value  string `json:"value,omitempty"`
}

// ModifyHeaderPayload contains the ordered operations applied to message headers.
type ModifyHeaderPayload struct {
	Operations []ModifyHeaderOperation `json:"operations"`
}

// protectedModifyHeaders blocks rule edits to identity, authentication, routing,
// and content-framing fields that other services rely on as trusted message facts.
var protectedModifyHeaders = map[string]struct{}{
	"dkim-signature":               {},
	"authentication-results":       {},
	"arc-seal":                     {},
	"arc-message-signature":        {},
	"arc-authentication-results":   {},
	"received-spf":                 {},
	"vbr-info":                     {},
	"return-path":                  {},
	"delivered-to":                 {},
	"envelope-to":                  {},
	"x-envelope-to":                {},
	"x-spam-status":                {},
	"x-spam-flag":                  {},
	"x-spam-level":                 {},
	"x-spam-score":                 {},
	"x-virus-status":               {},
	"x-virus-scanned":              {},
	"message-id":                   {},
	"x-corbie-id":                  {},
	"x-corbie-original-message-id": {},
	"bcc":                          {},
	"mime-version":                 {},
	"content-type":                 {},
	"content-transfer-encoding":    {},
	"content-disposition":          {},
	"received":                     {},
	"from":                         {},
	"sender":                       {},
}

// AddRecipientPayload carries the envelope recipients added before terminal routing.
type AddRecipientPayload struct {
	Recipients []string `json:"recipients"`
}

// SMTPForwardPayload identifies a verified tenant-owned forwarding destination.
type SMTPForwardPayload struct {
	DestinationRef string `json:"destination_ref"`
}

// SMTPRelayPayload identifies an inbound relay and optional dedicated source pool.
type SMTPRelayPayload struct {
	RelayRef string `json:"relay_ref"`
	PoolID   string `json:"pool_id,omitempty"`
}

// S3StorePayload identifies a tenant storage integration and the object key a
// routing script computed. The key is validated by internal/objectkey.
type S3StorePayload struct {
	StorageRef string `json:"storage_ref"`
	ObjectKey  string `json:"object_key"`
}

// AutoReplyPayload identifies the tenant auto-reply template to render.
type AutoReplyPayload struct {
	TemplateRef string `json:"template_ref"`
}

// AutoReplyTemplateHeader holds one validated template-generated header. The type lives in
// mail/autoreplytmpl, which validates templates and may not import routing (ARCHITECTURE.md
// rule 1); this name keeps the routing and control-plane callers unchanged.
type AutoReplyTemplateHeader = autoreplytmpl.Header

var protectedAutoReplyHeaders = map[string]struct{}{
	"from":                         {},
	"to":                           {},
	"cc":                           {},
	"bcc":                          {},
	"reply-to":                     {},
	"sender":                       {},
	"subject":                      {},
	"date":                         {},
	"message-id":                   {},
	"in-reply-to":                  {},
	"references":                   {},
	"auto-submitted":               {},
	"mime-version":                 {},
	"content-type":                 {},
	"content-transfer-encoding":    {},
	"content-disposition":          {},
	"return-path":                  {},
	"received":                     {},
	"dkim-signature":               {},
	"authentication-results":       {},
	"arc-seal":                     {},
	"arc-message-signature":        {},
	"arc-authentication-results":   {},
	"received-spf":                 {},
	"delivered-to":                 {},
	"envelope-to":                  {},
	"x-envelope-to":                {},
	"x-corbie-id":                  {},
	"x-corbie-original-message-id": {},
}

// decode strictly decodes one JSON payload into T, rejecting unknown fields and trailing values.
// Action payloads decode through DecodePayload so the registry stays authoritative.
func decode[T any](raw []byte) (T, error) {
	var value T
	if err := DecodeInto(raw, &value); err != nil {
		return value, err
	}
	return value, nil
}

// DecodeInto strictly decodes one JSON payload into target; empty input leaves its zero value unchanged.
func DecodeInto(raw []byte, target any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}

	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			return fmt.Errorf("payload must contain a single JSON object")
		}
		return err
	}

	return nil
}

// ObjectPayload returns a defensive copy of a JSON object payload. Empty input
// represents an empty object for actions without runtime options.
func ObjectPayload(raw []byte) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte(`{}`), nil
	}
	if trimmed[0] != '{' {
		return nil, fmt.Errorf("payload must be a JSON object")
	}
	return append([]byte(nil), trimmed...), nil
}

// DefaultObjectPayload returns an empty object for empty input and otherwise copies the payload bytes.
func DefaultObjectPayload(raw []byte) []byte {
	if len(bytes.TrimSpace(raw)) == 0 {
		return []byte(`{}`)
	}
	return append([]byte(nil), raw...)
}

// ValidateDeliverDedicatedPayload parses the required dedicated pool UUID.
func ValidateDeliverDedicatedPayload(payload DeliverDedicatedPayload) (uuid.UUID, error) {
	poolID := strings.TrimSpace(payload.PoolID)
	if poolID == "" {
		return uuid.Nil(), fmt.Errorf("pool_id is required")
	}
	parsedPoolID, err := uuid.Parse(poolID)
	if err != nil {
		return uuid.Nil(), fmt.Errorf("pool_id must be a valid UUID")
	}
	return parsedPoolID, nil
}

// ValidateSmarthostRelayPayload normalizes a relay reference and optional pool UUID.
func ValidateSmarthostRelayPayload(payload SmarthostRelayPayload) (string, uuid.UUID, error) {
	relayRef := strings.TrimSpace(payload.RelayRef)
	if relayRef == "" {
		return "", uuid.Nil(), fmt.Errorf("relay_ref is required")
	}
	poolID, err := parseOptionalRelayPoolID(payload.PoolID)
	if err != nil {
		return "", uuid.Nil(), err
	}
	return relayRef, poolID, nil
}

// ValidateSMTPRelayPayload normalizes an inbound relay reference and optional pool UUID.
func ValidateSMTPRelayPayload(payload SMTPRelayPayload) (string, uuid.UUID, error) {
	relayRef := strings.TrimSpace(payload.RelayRef)
	if relayRef == "" {
		return "", uuid.Nil(), fmt.Errorf("relay_ref is required")
	}
	poolID, err := parseOptionalRelayPoolID(payload.PoolID)
	if err != nil {
		return "", uuid.Nil(), err
	}
	return relayRef, poolID, nil
}

func parseOptionalRelayPoolID(value string) (uuid.UUID, error) {
	trimmedValue := strings.TrimSpace(value)
	if trimmedValue == "" {
		return uuid.Nil(), nil
	}
	parsedPoolID, err := uuid.Parse(trimmedValue)
	if err != nil {
		return uuid.Nil(), fmt.Errorf("pool_id must be a valid UUID")
	}
	return parsedPoolID, nil
}

// ValidateAutoReplyPayload returns the required normalized template reference.
func ValidateAutoReplyPayload(payload AutoReplyPayload) (string, error) {
	templateRef := strings.TrimSpace(payload.TemplateRef)
	if templateRef == "" {
		return "", fmt.Errorf("template_ref is required")
	}
	return templateRef, nil
}

// NormalizeAutoReplyHeaderName canonicalizes a header name and rejects protected fields.
func NormalizeAutoReplyHeaderName(value string) (string, error) {
	trimmedValue := strings.TrimSpace(value)
	if trimmedValue == "" {
		return "", fmt.Errorf("header name is empty")
	}
	for _, r := range trimmedValue {
		if r <= 32 || r >= 127 || r == ':' {
			return "", fmt.Errorf("header name %q is invalid", value)
		}
	}
	canonicalName := textproto.CanonicalMIMEHeaderKey(trimmedValue)
	if _, protected := protectedAutoReplyHeaders[strings.ToLower(canonicalName)]; protected {
		return "", fmt.Errorf("header %q is protected", canonicalName)
	}
	return canonicalName, nil
}

// ValidateAutoReplyHeaderValue rejects injection and unsupported control characters.
func ValidateAutoReplyHeaderValue(name, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("header %q value must not contain line breaks", name)
	}
	if hasNonASCII(value) {
		return fmt.Errorf("header %q value must be ASCII", name)
	}
	for index := range len(value) {
		if (value[index] < 32 && value[index] != '\t') || value[index] == 127 {
			return fmt.Errorf("header %q value contains a control character", name)
		}
	}
	return nil
}

// ValidateRejectPayload enforces 5xx SMTP and enhanced-status values.
func ValidateRejectPayload(payload RejectPayload) error {
	if payload.SMTPStatusCode != 0 && (payload.SMTPStatusCode < 500 || payload.SMTPStatusCode > 599) {
		return fmt.Errorf("smtp_status_code must be in the 5xx range")
	}
	if value := strings.TrimSpace(payload.EnhancedStatusCode); value != "" {
		if _, err := ParseEnhancedStatusCode(value); err != nil {
			return fmt.Errorf("enhanced_status_code is invalid: %w", err)
		}
	}
	return nil
}

// ParseEnhancedStatusCode parses the class.subject.detail form for a 5xx rejection.
func ParseEnhancedStatusCode(value string) ([3]int, error) {
	parts := strings.Split(strings.TrimSpace(value), ".")
	if len(parts) != 3 {
		return [3]int{}, fmt.Errorf("must use class.subject.detail format")
	}

	var code [3]int
	for index, part := range parts {
		component, err := strconv.Atoi(part)
		if err != nil || component < 0 {
			return [3]int{}, fmt.Errorf("component %q must be a non-negative integer", part)
		}
		code[index] = component
	}
	if code[0] != 5 {
		return [3]int{}, fmt.Errorf("class must be 5 for rejection, got %d", code[0])
	}

	return code, nil
}

// IsProtectedModifyHeader reports whether a routing script may not modify the named header.
func IsProtectedModifyHeader(header string) bool {
	_, protected := protectedModifyHeaders[strings.ToLower(strings.TrimSpace(header))]
	return protected
}

// NormalizeModifyHeaderName validates and canonicalizes an RFC 5322 field name.
func NormalizeModifyHeaderName(value string) (string, error) {
	trimmedValue := strings.TrimSpace(value)
	if trimmedValue == "" {
		return "", fmt.Errorf("header must not be empty")
	}
	for _, r := range trimmedValue {
		if r <= 32 || r >= 127 || r == ':' {
			return "", fmt.Errorf("header %q is invalid", value)
		}
	}
	canonicalName := textproto.CanonicalMIMEHeaderKey(trimmedValue)
	if IsProtectedModifyHeader(canonicalName) {
		return "", fmt.Errorf("header %q is protected and cannot be modified", canonicalName)
	}
	return canonicalName, nil
}

// ValidateModifyHeaderPayload validates all header operations before any are applied.
func ValidateModifyHeaderPayload(payload ModifyHeaderPayload) error {
	if len(payload.Operations) == 0 {
		return fmt.Errorf("operations must not be empty")
	}
	for index, operation := range payload.Operations {
		header, err := NormalizeModifyHeaderName(operation.Header)
		if err != nil {
			return fmt.Errorf("operation[%d]: %w", index, err)
		}
		switch operation.Op {
		case "append", "set":
			if operation.Value == "" {
				return fmt.Errorf("operation[%d]: value is required for op %q", index, operation.Op)
			}
			if err := ValidateAutoReplyHeaderValue(header, operation.Value); err != nil {
				return fmt.Errorf("operation[%d]: %w", index, err)
			}
		case "remove":
			if operation.Value != "" {
				return fmt.Errorf("operation[%d]: value must be omitted for op %q", index, operation.Op)
			}
		default:
			return fmt.Errorf("operation[%d]: op %q is not one of append, set, remove", index, operation.Op)
		}
	}
	return nil
}

// ValidateAddRecipientPayload parses and deduplicates SMTP envelope recipients.
func ValidateAddRecipientPayload(payload AddRecipientPayload) ([]string, error) {
	if len(payload.Recipients) == 0 {
		return nil, fmt.Errorf("recipients must not be empty")
	}

	normalizedRecipients := make([]string, 0, len(payload.Recipients))
	for index, recipient := range payload.Recipients {
		normalizedRecipient, err := ValidateMailbox(recipient, fmt.Sprintf("recipients[%d]", index))
		if err != nil {
			return nil, err
		}
		normalizedRecipients = MergeRecipients(normalizedRecipients, []string{normalizedRecipient})
	}

	return normalizedRecipients, nil
}

// ValidateMailbox parses a mailbox and annotates errors with the input field name.
func ValidateMailbox(raw string, field string) (string, error) {
	parsedRecipient, err := mailaddr.ParseMailbox(raw)
	if err != nil {
		return "", fmt.Errorf("%s: parse mailbox %q: %w", field, raw, err)
	}
	normalizedRecipient := strings.TrimSpace(parsedRecipient.String())
	if normalizedRecipient == "" {
		return "", fmt.Errorf("%s mailbox is empty", field)
	}
	return normalizedRecipient, nil
}

// MergeRecipients preserves order while trimming and removing exact duplicate addresses.
func MergeRecipients(existing []string, additions []string) []string {
	merged := make([]string, 0, len(existing)+len(additions))
	seen := make(map[string]struct{}, len(existing)+len(additions))
	for _, recipient := range append(append([]string(nil), existing...), additions...) {
		recipient = strings.TrimSpace(recipient)
		if recipient == "" {
			continue
		}
		if _, ok := seen[recipient]; ok {
			continue
		}
		seen[recipient] = struct{}{}
		merged = append(merged, recipient)
	}
	return merged
}

func hasNonASCII(value string) bool {
	for _, r := range value {
		if r > 127 {
			return true
		}
	}
	return false
}

// ValidateSMTPForwardPayload returns a normalized reference within the supported length and character set.
func ValidateSMTPForwardPayload(payload SMTPForwardPayload) (string, error) {
	destinationRef := strings.TrimSpace(payload.DestinationRef)
	if destinationRef == "" {
		return "", fmt.Errorf("destination_ref is required")
	}
	if len(destinationRef) > 100 || !resourceRefPattern.MatchString(destinationRef) {
		return "", fmt.Errorf("destination_ref must match %s and contain at most 100 characters", resourceRefPattern.String())
	}
	return destinationRef, nil
}

// ValidateS3StorePayload validates the storage reference and the object key.
func ValidateS3StorePayload(payload S3StorePayload) (string, string, error) {
	storageRef := strings.TrimSpace(payload.StorageRef)
	if storageRef == "" {
		return "", "", fmt.Errorf("storage_ref is required")
	}
	if err := objectkey.Validate(payload.ObjectKey); err != nil {
		return "", "", err
	}
	return storageRef, payload.ObjectKey, nil
}
