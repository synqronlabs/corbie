// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"

	events "corbie.sh/api/proto/gen/corbie/v1"
	egress "corbie.sh/egresspool"
	"corbie.sh/mail/mailaddr"
	"corbie.sh/routing/actionvalidation"
	db "corbie.sh/store/postgres/gen"
)

const (
	autoReplyTemplateMaxBytes       = 1 << 20
	verifiedSendingDomainStatus     = "verified"
	autoReplyDefaultMessageIDDomain = "localhost"
)

type autoReplyBuildResult struct {
	task              egressPublishTask
	suppressionReason string
	templateRef       string
	senderAddress     string
	recipientAddress  string
}

type autoReplyHeaderAddress struct {
	Address     string
	DisplayName string
}

func buildAutoReplyPublishTask(
	ctx context.Context,
	routes inboundRouteResolver,
	input mtaTaskInput,
	originalHeaders mail.Headers,
	originalMailFrom string,
	inboundRecipient acceptedRecipient,
) (autoReplyBuildResult, error) {
	if routes == nil {
		return autoReplyBuildResult{}, fmt.Errorf("smtp mta inbound route resolver is nil")
	}
	templateRef, templateRow, err := loadAutoReplyTemplate(ctx, routes, input)
	if err != nil {
		return autoReplyBuildResult{}, err
	}

	replyRecipient, suppressed, err := normalizeAutoReplyRecipient(originalMailFrom)
	if err != nil {
		return autoReplyBuildResult{}, err
	}
	if suppressed {
		return autoReplyBuildResult{suppressionReason: "null_reverse_path_sender"}, nil
	}
	if reason := automatedMessageSuppressionReason(originalHeaders); reason != "" {
		return autoReplyBuildResult{suppressionReason: reason}, nil
	}

	fromAddress, signingDomain, err := validateAutoReplyFromAddress(ctx, routes, input.recipient.route.TenantID, templateRow.FromAddress)
	if err != nil {
		return autoReplyBuildResult{}, err
	}
	if mailboxesEqual(replyRecipient, fromAddress) {
		return autoReplyBuildResult{suppressionReason: "sender_matches_reply_address"}, nil
	}

	content, err := renderAutoReply(templateRow, newAutoReplyTemplateData(input.acceptedAt, originalHeaders, originalMailFrom, inboundRecipient))
	if err != nil {
		return autoReplyBuildResult{}, err
	}
	headerBlock, body, bodyType, requiresUTF8, err := buildAutoReplyMessage(input.acceptedAt, fromAddress, replyRecipient, content, originalHeaders)
	if err != nil {
		return autoReplyBuildResult{}, err
	}
	task, err := autoReplyTask(input, replyRecipient, signingDomain, buildRawMessage(headerBlock, body), bodyType, requiresUTF8)
	if err != nil {
		return autoReplyBuildResult{}, err
	}
	return autoReplyBuildResult{
		task:             task,
		templateRef:      templateRef,
		senderAddress:    fromAddress,
		recipientAddress: replyRecipient,
	}, nil
}

// loadAutoReplyTemplate resolves the action's template in the recipient's tenant; it must be
// active and within the size limits.
func loadAutoReplyTemplate(ctx context.Context, routes inboundRouteResolver, input mtaTaskInput) (string, db.AutoReplyTemplate, error) {
	payload, err := actionvalidation.DecodePayload[actionvalidation.AutoReplyPayload](actionAutoReply, input.routingDecision.TerminalActionPayload)
	if err != nil {
		return "", db.AutoReplyTemplate{}, fmt.Errorf("decode %s action payload: %w", actionAutoReply, err)
	}
	templateRef, err := actionvalidation.ValidateAutoReplyPayload(payload)
	if err != nil {
		return "", db.AutoReplyTemplate{}, fmt.Errorf("validate %s action payload: %w", actionAutoReply, err)
	}
	templateRow, err := routes.GetAutoReplyTemplateByRef(ctx, db.GetAutoReplyTemplateByRefParams{
		TenantID:    input.recipient.route.TenantID,
		TemplateRef: templateRef,
	})
	if err != nil {
		return "", db.AutoReplyTemplate{}, fmt.Errorf("lookup auto reply template %q: %w", templateRef, err)
	}
	if templateRow.IsActive != nil && !*templateRow.IsActive {
		return "", db.AutoReplyTemplate{}, fmt.Errorf("auto reply template %q is inactive", templateRef)
	}
	if err := validateAutoReplyTemplateSize(templateRow); err != nil {
		return "", db.AutoReplyTemplate{}, err
	}
	return templateRef, templateRow, nil
}

func renderAutoReply(templateRow db.AutoReplyTemplate, data map[string]any) (autoReplyContent, error) {
	subject, err := renderAutoReplyTextTemplate(templateRow.Subject, data)
	if err != nil {
		return autoReplyContent{}, fmt.Errorf("render auto reply subject: %w", err)
	}
	textBody, err := renderAutoReplyOptionalTextTemplate(templateRow.TextBody, data)
	if err != nil {
		return autoReplyContent{}, fmt.Errorf("render auto reply text body: %w", err)
	}
	htmlBody, err := renderAutoReplyOptionalHTMLTemplate(templateRow.HtmlBody, data)
	if err != nil {
		return autoReplyContent{}, fmt.Errorf("render auto reply html body: %w", err)
	}
	headers, err := renderAutoReplyHeaders(templateRow.Headers, data)
	if err != nil {
		return autoReplyContent{}, err
	}
	return autoReplyContent{subject: subject, textBody: textBody, htmlBody: htmlBody, headers: headers}, nil
}

// autoReplyTask spools the reply and builds its egress task: system traffic, from the null
// reverse path, signed for the template's sending domain.
func autoReplyTask(input mtaTaskInput, replyRecipient, signingDomain string, rawMessage []byte, bodyType ravenserver.BodyType, requiresUTF8 bool) (egressPublishTask, error) {
	taskID := input.taskID("smtp", events.TerminalActionType_TERMINAL_ACTION_TYPE_AUTO_REPLY.String(), replyRecipient)
	tempMessagePath, _, _, err := streamBodyToSpool(
		input.scratchRoot(),
		mtaMessageScratchRelativePath(input.sessionID, input.acceptedAt),
		bytes.NewReader(rawMessage),
	)
	if err != nil {
		return egressPublishTask{}, fmt.Errorf("spool auto reply message: %w", err)
	}
	defer removeScratchFiles([]string{tempMessagePath})

	replyInput := input.withRecipientAddress(replyRecipient)
	// Auto-replies are generated by Corbie and must use the reserved system
	// traffic class independently of the originating listener's class.
	replyInput.listener.StreamType = egress.StreamTypeSystem
	// Automatic responses use a null reverse path so delivery failures and
	// other automatic responders cannot generate a response loop.
	replyInput.mailFrom = "<>"
	replyInput.messagePath = tempMessagePath
	replyInput.authenticationResultsHeader = ""
	replyInput.bodyType = bodyType
	replyInput.requiresUTF8 = requiresUTF8
	replyInput.requireTLS = false
	replyInput.deliveryBy = nil
	replyInput.dsnReturn = ""
	replyInput.dsnEnvelopeID = ""

	payloadMessage, err := replyInput.payload(taskID)
	if err != nil {
		return egressPublishTask{}, fmt.Errorf("build auto reply payload: %w", err)
	}
	delivery := &smtpDelivery{terminalActionType: events.TerminalActionType_TERMINAL_ACTION_TYPE_AUTO_REPLY}
	deliveryTarget, err := delivery.deliveryTarget()
	if err != nil {
		removeScratchFiles([]string{payloadMessage.GetSpoolKey()})
		return egressPublishTask{}, fmt.Errorf("resolve auto reply delivery target: %w", err)
	}
	task := &events.SmtpEgressTask{
		Metadata:              replyInput.metadata(taskID),
		Payload:               payloadMessage,
		DeliveryTarget:        deliveryTarget,
		SigningPolicy:         events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD,
		StandardSigningDomain: signingDomain,
	}
	return newSMTPPublishTask(task, delivery, replyInput.listener.StreamType), nil
}

func automatedMessageSuppressionReason(headers mail.Headers) string {
	for _, value := range headers.GetAll("Auto-Submitted") {
		value = strings.TrimSpace(value)
		if value != "" && !strings.EqualFold(value, "no") {
			return "auto_submitted"
		}
	}
	for _, value := range headers.GetAll("X-Auto-Response-Suppress") {
		for token := range strings.SplitSeq(value, ",") {
			switch strings.ToLower(strings.TrimSpace(token)) {
			case "all", "autoreply", "oof":
				return "auto_response_suppress"
			}
		}
	}
	for _, value := range headers.GetAll("Precedence") {
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "bulk", "junk", "list":
			return "bulk_or_list_message"
		}
	}
	for _, value := range headers.GetAll("List-Id") {
		if strings.TrimSpace(value) != "" {
			return "mailing_list_message"
		}
	}
	return ""
}

func mailboxesEqual(left, right string) bool {
	leftAddress, leftErr := mailaddr.ParseMailbox(left)
	rightAddress, rightErr := mailaddr.ParseMailbox(right)
	if leftErr != nil || rightErr != nil {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(leftAddress.LocalPart), strings.TrimSpace(rightAddress.LocalPart)) &&
		strings.EqualFold(normalizeSendingDomain(leftAddress.Domain), normalizeSendingDomain(rightAddress.Domain))
}

func validateAutoReplyTemplateSize(template db.AutoReplyTemplate) error {
	sizeBytes := len(template.FromAddress) + len(template.Subject) + len(template.Headers)
	if template.TextBody != nil {
		sizeBytes += len(*template.TextBody)
	}
	if template.HtmlBody != nil {
		sizeBytes += len(*template.HtmlBody)
	}
	if sizeBytes > autoReplyTemplateMaxBytes {
		return fmt.Errorf("auto reply template %q exceeds the 1 MiB size limit", template.TemplateRef)
	}
	return nil
}

func normalizeAutoReplyRecipient(originalMailFrom string) (string, bool, error) {
	trimmed := strings.TrimSpace(strings.Trim(originalMailFrom, "<>"))
	if trimmed == "" {
		return "", true, nil
	}

	parsedAddress, err := mailaddr.ParseEnvelope(originalMailFrom)
	if err != nil {
		return "", false, fmt.Errorf("parse auto reply recipient %q: %w", originalMailFrom, err)
	}
	normalizedAddress := strings.TrimSpace(parsedAddress.String())
	if normalizedAddress == "" {
		return "", true, nil
	}
	return normalizedAddress, false, nil
}

func validateAutoReplyFromAddress(ctx context.Context, routes inboundRouteResolver, tenantID uuid.UUID, rawAddress string) (string, string, error) {
	trimmedAddress := strings.TrimSpace(rawAddress)
	if trimmedAddress == "" {
		return "", "", fmt.Errorf("auto reply from_address is empty")
	}

	parsedAddress, err := mailaddr.ParseMailbox(trimmedAddress)
	if err != nil {
		return "", "", fmt.Errorf("parse auto reply from_address %q: %w", trimmedAddress, err)
	}
	domain, err := resolveExactAutoReplySendingDomain(ctx, routes, tenantID, parsedAddress.Domain)
	if err != nil {
		return "", "", fmt.Errorf("validate auto reply from_address %q: %w", trimmedAddress, err)
	}

	normalizedAddress := strings.TrimSpace(parsedAddress.String())
	if normalizedAddress == "" {
		return "", "", fmt.Errorf("auto reply from_address %q resolves to an empty mailbox", trimmedAddress)
	}
	return normalizedAddress, normalizeSendingDomain(domain.DomainName), nil
}

func resolveExactAutoReplySendingDomain(ctx context.Context, routes inboundRouteResolver, tenantID uuid.UUID, domain string) (db.Domain, error) {
	normalizedDomain := normalizeSendingDomain(domain)
	if normalizedDomain == "" {
		return db.Domain{}, fmt.Errorf("address domain is empty")
	}

	resolvedDomain, err := routes.GetDomainByName(ctx, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: normalizedDomain,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.Domain{}, fmt.Errorf("tenant does not own exact sending domain %q", normalizedDomain)
		}
		return db.Domain{}, fmt.Errorf("lookup tenant sending domain %q: %w", normalizedDomain, err)
	}
	if !resolvedDomain.SendingEnabled {
		return db.Domain{}, fmt.Errorf("tenant domain %q is not enabled for outbound sending", normalizedDomain)
	}
	if resolvedDomain.Status == nil || !strings.EqualFold(strings.TrimSpace(*resolvedDomain.Status), verifiedSendingDomainStatus) {
		return db.Domain{}, fmt.Errorf("tenant sending domain %q is not verified", normalizedDomain)
	}
	if resolvedDomain.DkimVerified == nil || !*resolvedDomain.DkimVerified {
		return db.Domain{}, fmt.Errorf("tenant sending domain %q is not DKIM verified", normalizedDomain)
	}
	return resolvedDomain, nil
}

func normalizeSendingDomain(domain string) string {
	normalizedDomain := strings.ToLower(strings.TrimSpace(domain))
	return strings.TrimSuffix(normalizedDomain, ".")
}

func newAutoReplyTemplateData(acceptedAt time.Time, originalHeaders mail.Headers, originalMailFrom string, inboundRecipient acceptedRecipient) map[string]any {
	senderHeader := parseAutoReplyHeaderAddress(originalHeaders.Get("From"))
	messageSubject := decodeAutoReplyHeaderValue(originalHeaders.Get("Subject"))
	mailboxAddress := strings.TrimSpace(inboundRecipient.address)
	mailboxLocalPart, mailboxDomain := splitMailboxAddress(mailboxAddress)

	return map[string]any{
		"reply": map[string]any{
			"accepted_at_utc": acceptedAt.UTC().Format(time.RFC3339),
		},
		"sender": map[string]any{
			"envelope": map[string]any{
				"address": strings.TrimSpace(strings.Trim(originalMailFrom, "<>")),
			},
			"header": map[string]any{
				"address":      senderHeader.Address,
				"display_name": senderHeader.DisplayName,
			},
		},
		"message": map[string]any{
			"subject": messageSubject,
		},
		"mailbox": map[string]any{
			"address":    mailboxAddress,
			"local_part": mailboxLocalPart,
			"domain":     mailboxDomain,
		},
		"route": map[string]any{
			"domain": strings.TrimSpace(inboundRecipient.route.DomainName),
		},
	}
}

func parseAutoReplyHeaderAddress(value string) autoReplyHeaderAddress {
	parsedAddresses, err := mailaddr.ParseAddressList(value)
	if err != nil || len(parsedAddresses) == 0 {
		return autoReplyHeaderAddress{}
	}
	return autoReplyHeaderAddress{
		Address:     strings.TrimSpace(parsedAddresses[0].String()),
		DisplayName: strings.TrimSpace(parsedAddresses[0].DisplayName),
	}
}

func splitMailboxAddress(address string) (string, string) {
	trimmedAddress := strings.TrimSpace(address)
	if trimmedAddress == "" {
		return "", ""
	}
	if parsedAddress, err := mailaddr.ParseEnvelope(trimmedAddress); err == nil {
		return localAndDomain(parsedAddress.String())
	}
	return localAndDomain(trimmedAddress)
}

func localAndDomain(address string) (string, string) {
	localPart, domain, ok := strings.Cut(strings.TrimSpace(address), "@")
	if !ok {
		return strings.TrimSpace(address), ""
	}
	return strings.TrimSpace(localPart), strings.TrimSpace(domain)
}

func decodeAutoReplyHeaderValue(value string) string {
	trimmedValue := strings.TrimSpace(value)
	if trimmedValue == "" {
		return ""
	}
	decodedValue, err := new(mime.WordDecoder).DecodeHeader(trimmedValue)
	if err != nil {
		return trimmedValue
	}
	return decodedValue
}

func renderAutoReplyTextTemplate(source string, data map[string]any) (string, error) {
	tmpl, err := compiledAutoReplyTextTemplate(source)
	if err != nil {
		return "", err
	}
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, data); err != nil {
		return "", err
	}
	return rendered.String(), nil
}

func renderAutoReplyOptionalTextTemplate(source *string, data map[string]any) (*string, error) {
	if source == nil {
		return nil, nil
	}
	rendered, err := renderAutoReplyTextTemplate(*source, data)
	if err != nil {
		return nil, err
	}
	return &rendered, nil
}

func renderAutoReplyOptionalHTMLTemplate(source *string, data map[string]any) (*string, error) {
	if source == nil {
		return nil, nil
	}
	tmpl, err := compiledAutoReplyHTMLTemplate(*source)
	if err != nil {
		return nil, err
	}
	var rendered bytes.Buffer
	if err := tmpl.Execute(&rendered, data); err != nil {
		return nil, err
	}
	out := rendered.String()
	return &out, nil
}

func renderAutoReplyHeaders(raw []byte, data map[string]any) (mail.Headers, error) {
	trimmedRaw := bytes.TrimSpace(raw)
	if len(trimmedRaw) == 0 || bytes.Equal(trimmedRaw, []byte("null")) {
		return nil, nil
	}

	var configuredHeaders []actionvalidation.AutoReplyTemplateHeader
	if err := actionvalidation.DecodeInto(trimmedRaw, &configuredHeaders); err != nil {
		return nil, fmt.Errorf("decode auto reply template headers: %w", err)
	}

	renderedHeaders := make(mail.Headers, 0, len(configuredHeaders))
	for index, configuredHeader := range configuredHeaders {
		headerName, err := actionvalidation.NormalizeAutoReplyHeaderName(configuredHeader.Name)
		if err != nil {
			return nil, fmt.Errorf("auto reply template headers[%d]: %w", index, err)
		}
		renderedValue, err := renderAutoReplyTextTemplate(configuredHeader.Value, data)
		if err != nil {
			return nil, fmt.Errorf("render auto reply template header %q: %w", headerName, err)
		}
		if err := actionvalidation.ValidateAutoReplyHeaderValue(headerName, renderedValue); err != nil {
			return nil, fmt.Errorf("auto reply template header %q: %w", headerName, err)
		}
		renderedHeaders = append(renderedHeaders, mail.Header{Name: headerName, Value: renderedValue})
	}

	return renderedHeaders, nil
}

// autoReplyContent is a template rendered for one message: the subject, the text and HTML bodies
// (either may be absent), and the template's extra headers.
type autoReplyContent struct {
	subject  string
	textBody *string
	htmlBody *string
	headers  mail.Headers
}

func buildAutoReplyMessage(
	acceptedAt time.Time,
	fromAddress string,
	toAddress string,
	content autoReplyContent,
	originalHeaders mail.Headers,
) ([]byte, []byte, ravenserver.BodyType, bool, error) {
	trimmedSubject := strings.TrimSpace(content.subject)
	if trimmedSubject == "" {
		return nil, nil, ravenserver.Body7Bit, false, fmt.Errorf("auto reply subject is empty")
	}
	if strings.ContainsAny(trimmedSubject, "\r\n") {
		return nil, nil, ravenserver.Body7Bit, false, fmt.Errorf("auto reply subject must not contain line breaks")
	}

	body, contentType, contentTransferEncoding, bodyType, err := buildAutoReplyBody(content.textBody, content.htmlBody)
	if err != nil {
		return nil, nil, ravenserver.Body7Bit, false, err
	}

	headers := mail.Headers{
		{Name: "Date", Value: acceptedAt.UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: fromAddress},
		{Name: "To", Value: toAddress},
		{Name: "Subject", Value: encodeAutoReplyUnstructured(trimmedSubject)},
		{Name: "Auto-Submitted", Value: "auto-replied"},
		{Name: "MIME-Version", Value: "1.0"},
		{Name: "Content-Type", Value: contentType},
	}
	if contentTransferEncoding != "" {
		headers = append(headers, mail.Header{Name: "Content-Transfer-Encoding", Value: contentTransferEncoding})
	}
	if originalMessageID := normalizeMessageIDHeader(originalHeaders.Get("Message-ID")); originalMessageID != "" {
		headers = append(headers,
			mail.Header{Name: "In-Reply-To", Value: originalMessageID},
			mail.Header{Name: "References", Value: originalMessageID},
		)
	}
	headers = append(headers, content.headers...)
	messageID, err := generateAutoReplyMessageID(fromAddress)
	if err != nil {
		return nil, nil, ravenserver.Body7Bit, false, err
	}
	headers = append(headers, mail.Header{Name: "Message-ID", Value: messageID})

	if err := headers.Validate(); err != nil {
		return nil, nil, ravenserver.Body7Bit, false, fmt.Errorf("validate auto reply headers: %w", err)
	}

	requiresUTF8 := hasNonASCII(fromAddress) || hasNonASCII(toAddress)
	return headers.ToRaw(), body, bodyType, requiresUTF8, nil
}

func buildAutoReplyBody(textBody, htmlBody *string) ([]byte, string, string, ravenserver.BodyType, error) {
	switch {
	case textBody != nil && htmlBody != nil:
		normalizedTextBody := normalizeAutoReplyBody(*textBody)
		normalizedHTMLBody := normalizeAutoReplyBody(*htmlBody)
		var body bytes.Buffer
		writer := multipart.NewWriter(&body)

		textHeader := textproto.MIMEHeader{}
		textHeader.Set("Content-Type", `text/plain; charset=UTF-8`)
		textHeader.Set("Content-Transfer-Encoding", contentTransferEncoding(normalizedTextBody))
		textPart, err := writer.CreatePart(textHeader)
		if err != nil {
			return nil, "", "", ravenserver.Body7Bit, fmt.Errorf("create auto reply text part: %w", err)
		}
		if _, err := io.WriteString(textPart, normalizedTextBody); err != nil {
			return nil, "", "", ravenserver.Body7Bit, fmt.Errorf("write auto reply text part: %w", err)
		}

		htmlHeader := textproto.MIMEHeader{}
		htmlHeader.Set("Content-Type", `text/html; charset=UTF-8`)
		htmlHeader.Set("Content-Transfer-Encoding", contentTransferEncoding(normalizedHTMLBody))
		htmlPart, err := writer.CreatePart(htmlHeader)
		if err != nil {
			return nil, "", "", ravenserver.Body7Bit, fmt.Errorf("create auto reply html part: %w", err)
		}
		if _, err := io.WriteString(htmlPart, normalizedHTMLBody); err != nil {
			return nil, "", "", ravenserver.Body7Bit, fmt.Errorf("write auto reply html part: %w", err)
		}

		if err := writer.Close(); err != nil {
			return nil, "", "", ravenserver.Body7Bit, fmt.Errorf("close auto reply multipart body: %w", err)
		}

		bodyType := ravenserver.Body7Bit
		if hasNonASCII(normalizedTextBody) || hasNonASCII(normalizedHTMLBody) {
			bodyType = ravenserver.Body8BitMIME
		}
		return body.Bytes(), fmt.Sprintf(`multipart/alternative; boundary=%q`, writer.Boundary()), "", bodyType, nil
	case textBody != nil:
		normalizedTextBody := normalizeAutoReplyBody(*textBody)
		bodyType := ravenserver.Body7Bit
		if hasNonASCII(normalizedTextBody) {
			bodyType = ravenserver.Body8BitMIME
		}
		return []byte(normalizedTextBody), `text/plain; charset=UTF-8`, contentTransferEncoding(normalizedTextBody), bodyType, nil
	case htmlBody != nil:
		normalizedHTMLBody := normalizeAutoReplyBody(*htmlBody)
		bodyType := ravenserver.Body7Bit
		if hasNonASCII(normalizedHTMLBody) {
			bodyType = ravenserver.Body8BitMIME
		}
		return []byte(normalizedHTMLBody), `text/html; charset=UTF-8`, contentTransferEncoding(normalizedHTMLBody), bodyType, nil
	default:
		return nil, "", "", ravenserver.Body7Bit, fmt.Errorf("auto reply template must define a text or html body")
	}
}

func normalizeAutoReplyBody(value string) string {
	normalizedValue := strings.ReplaceAll(value, "\r\n", "\n")
	normalizedValue = strings.ReplaceAll(normalizedValue, "\r", "\n")
	return strings.ReplaceAll(normalizedValue, "\n", "\r\n")
}

func contentTransferEncoding(value string) string {
	if hasNonASCII(value) {
		return "8bit"
	}
	return "7bit"
}

func encodeAutoReplyUnstructured(value string) string {
	if !hasNonASCII(value) {
		return value
	}
	return mime.QEncoding.Encode("utf-8", value)
}

func generateAutoReplyMessageID(fromAddress string) (string, error) { //nolint:unparam // uuid.NewV7 cannot fail
	domain := autoReplyDefaultMessageIDDomain
	if _, addressDomain := localAndDomain(fromAddress); addressDomain != "" {
		domain = addressDomain
	}
	return formatAutoReplyMessageID(uuid.NewV7(), domain), nil
}

func formatAutoReplyMessageID(messageUUID uuid.UUID, domain string) string {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		domain = autoReplyDefaultMessageIDDomain
	}
	return fmt.Sprintf("<%s@%s>", messageUUID.String(), domain)
}

func normalizeMessageIDHeader(value string) string {
	trimmedValue := strings.TrimSpace(value)
	if !strings.HasPrefix(trimmedValue, "<") || !strings.HasSuffix(trimmedValue, ">") {
		return ""
	}
	if _, err := mailaddr.ParseEnvelope(trimmedValue); err != nil {
		return ""
	}
	return trimmedValue
}

func hasNonASCII(value string) bool {
	for _, r := range value {
		if r > 127 {
			return true
		}
	}
	return false
}
