// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package systemmail

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"strings"
	"time"

	ravenclient "github.com/synqronlabs/raven/client"
	ravenmail "github.com/synqronlabs/raven/mail"

	"corbie.sh/mail/mailaddr"
)

// Transport delivers one rendered system message.
//
// A nil return means the submission server accepted the message for delivery.
// The queue decides whether to retry from the error category, so an
// implementation must classify its failures rather than return them raw: see
// ErrorCategory and Retryable.
type Transport interface {
	Deliver(ctx context.Context, delivery Delivery) error
}

// Delivery is one rendered message plus what the transport needs to submit it.
// The body is already rendered; the transport owns the envelope, the headers,
// and the delivery options.
type Delivery struct {
	// JobID is the queue row identifier. It seeds the Message-ID, so a retry of
	// the same message reuses it and the submission server can de-duplicate.
	JobID string
	// Kind names the message kind, for tracing and the Message-ID domain.
	Kind string
	// Recipient is the single envelope recipient.
	Recipient string
	// Subject is the SMTP Subject. It must already be free of line breaks.
	Subject string
	// HTML is the text/html alternative.
	HTML string
	// Text is the plain-text alternative, which every message carries.
	Text string
}

// SMTPConfig contains non-secret and already-resolved submission settings for
// system mail.
type SMTPConfig struct {
	Host           string
	Port           int
	TLSMode        string
	EHLOHostname   string
	FromAddress    string
	ReplyToAddress string
	Username       string
	Password       string
	// ConnectTimeoutSeconds, ReadTimeoutSeconds, and WriteTimeoutSeconds bound
	// one connection and each command on it.
	ConnectTimeoutSeconds int
	ReadTimeoutSeconds    int
	WriteTimeoutSeconds   int
}

// SMTPTransport submits system mail to the platform's own submission server, or
// to any SMTP server a self-hosted installation configures, through raven's
// client.
type SMTPTransport struct {
	dialer  *ravenclient.Dialer
	config  SMTPConfig
	from    ravenmail.MailboxAddress
	replyTo ravenmail.MailboxAddress
}

// NewSMTPTransport builds the transport on raven's SMTP client.
//
// Two TLS modes are offered, and neither sends credentials or a message over an
// unprotected hop: starttls_required refuses a server that does not negotiate
// STARTTLS, and implicit_tls connects with TLS from the first byte (port 465).
// A plaintext mode is deliberately absent.
func NewSMTPTransport(config SMTPConfig) (*SMTPTransport, error) {
	if strings.TrimSpace(config.Host) == "" {
		return nil, fmt.Errorf("system mail host is required")
	}
	if config.Port < 1 || config.Port > 65535 {
		return nil, fmt.Errorf("system mail port must be between 1 and 65535")
	}
	switch config.TLSMode {
	case "starttls_required", "implicit_tls":
	default:
		return nil, fmt.Errorf("system mail tls mode must be starttls_required or implicit_tls, not %q", config.TLSMode)
	}
	if strings.TrimSpace(config.EHLOHostname) == "" {
		return nil, fmt.Errorf("system mail EHLO hostname is required")
	}
	from, err := mailaddr.ParseMailbox(config.FromAddress)
	if err != nil {
		return nil, fmt.Errorf("parse system mail from address: %w", err)
	}
	replyTo, err := mailaddr.ParseMailbox(config.ReplyToAddress)
	if err != nil {
		return nil, fmt.Errorf("parse system mail reply-to address: %w", err)
	}
	if strings.TrimSpace(config.Username) == "" || config.Password == "" {
		return nil, fmt.Errorf("system mail submission credentials are required")
	}

	dialer := ravenclient.NewDialer(strings.TrimSpace(config.Host), config.Port)
	dialer.LocalName = strings.TrimSpace(config.EHLOHostname)
	dialer.TLSConfig = &tls.Config{
		MinVersion: tls.VersionTLS12,
		ServerName: strings.TrimSpace(config.Host),
	}
	dialer.Auth = &ravenclient.ClientAuth{
		Username: strings.TrimSpace(config.Username),
		Password: config.Password,
	}
	dialer.ConnectTimeout = config.connectTimeout()
	dialer.ReadTimeout = config.readTimeout()
	dialer.WriteTimeout = config.writeTimeout()
	if config.TLSMode == "implicit_tls" {
		dialer.SSL = true
	} else {
		dialer.StartTLS = true
		dialer.RequireTLS = true
	}
	return &SMTPTransport{dialer: dialer, config: config, from: from, replyTo: replyTo}, nil
}

// Deliver renders the delivery into an RFC 5322 multipart/alternative message
// and submits it over one TLS session, requesting no SMTP extension of the
// recipient.
func (t *SMTPTransport) Deliver(ctx context.Context, delivery Delivery) error {
	recipient, err := parseRecipient(delivery)
	if err != nil {
		return err
	}
	raw, err := t.buildMessage(delivery)
	if err != nil {
		return &deliveryError{category: "message_build", retryable: false, cause: err}
	}

	// System mail is low volume, so one connection per message keeps the
	// transport simple; a pool would add state with nothing to reuse.
	conn, err := t.dialer.DialContext(ctx)
	if err != nil {
		return classifyError(err)
	}
	result, sendErr := conn.SendRaw(t.envelope(recipient), bytes.NewReader(raw))
	if sendErr != nil {
		_ = conn.Close()
		return submissionOutcome(result, sendErr)
	}
	// The message is accepted at this point; a failed QUIT is session teardown,
	// not a delivery failure, so it must not make the queue send it again.
	_ = conn.Quit()
	return submissionOutcome(result, nil)
}

// parseRecipient validates the recipient and returns it as an envelope mailbox,
// so a value that could end a header line is refused before dialing.
func parseRecipient(delivery Delivery) (ravenmail.MailboxAddress, error) {
	if strings.TrimSpace(delivery.Recipient) == "" {
		return ravenmail.MailboxAddress{}, &deliveryError{category: "invalid_recipient", retryable: false, cause: errors.New("system mail recipient is required")}
	}
	recipient, err := mailaddr.ParseMailbox(delivery.Recipient)
	if err != nil {
		return ravenmail.MailboxAddress{}, &deliveryError{category: "invalid_recipient", retryable: false, cause: fmt.Errorf("parse system mail recipient: %w", err)}
	}
	return recipient, nil
}

// submissionOutcome decides whether a submission counted.
//
// A nil result without an error is not success: raven records no reply in that
// case, so completing the job there would report a delivery nobody observed. It
// is retryable, because the next attempt may well get a reply. A result that
// carries a rejected recipient is never reported as delivered.
func submissionOutcome(result *ravenclient.SendResult, sendErr error) error {
	if result != nil {
		for _, recipient := range result.RecipientResults {
			if recipient.Accepted {
				continue
			}
			if recipient.Error != nil {
				return classifyError(recipient.Error)
			}
			return &deliveryError{category: "smtp_permanent", retryable: false, cause: fmt.Errorf("system mail recipient %q was rejected without a reason", recipient.Address)}
		}
	}
	if sendErr != nil {
		return classifyError(sendErr)
	}
	if result == nil {
		return &deliveryError{
			category:  "no_reply",
			retryable: true,
			cause:     errors.New("system mail submission recorded no reply"),
		}
	}
	return nil
}

// envelope builds the SMTP envelope. It requests no SMTP extension from the
// recipient: REQUIRETLS (RFC 8689) and DELIVERBY (RFC 2852) may only be sent
// when the receiving server advertises them, and public mailbox providers
// advertise neither, so asking for them fails the delivery before MAIL FROM is
// issued. Transport security on the submission hop is still mandatory.
func (t *SMTPTransport) envelope(recipient ravenmail.MailboxAddress) ravenmail.Envelope {
	return ravenmail.Envelope{
		From: ravenmail.Path{Mailbox: t.from},
		To:   []ravenmail.Recipient{{Address: ravenmail.Path{Mailbox: recipient}}},
	}
}

// buildMessage assembles the message headers and a multipart/alternative body.
// Both alternatives are quoted-printable encoded, which keeps every line inside
// the SMTP line limit whatever the rendered HTML contains.
func (t *SMTPTransport) buildMessage(delivery Delivery) ([]byte, error) {
	subject := encodeSubject(delivery.Subject)
	body, boundary, err := alternatives(delivery)
	if err != nil {
		return nil, err
	}

	var message bytes.Buffer
	headers := [][2]string{
		{"From", mailaddr.Format(t.from)},
		{"To", delivery.Recipient},
		{"Reply-To", mailaddr.Format(t.replyTo)},
		{"Subject", subject},
		{"Date", time.Now().UTC().Format(time.RFC1123Z)},
		{"Message-ID", t.messageID(delivery)},
		{"Auto-Submitted", "auto-generated"},
		{"X-Corbie-System-Mail-Kind", delivery.Kind},
		{"MIME-Version", "1.0"},
		{"Content-Type", `multipart/alternative; boundary="` + boundary + `"`},
	}
	for _, header := range headers {
		if err := writeHeader(&message, header[0], header[1]); err != nil {
			return nil, err
		}
	}
	message.WriteString("\r\n")
	message.Write(body)
	return message.Bytes(), nil
}

func (t *SMTPTransport) messageID(delivery Delivery) string {
	return "<" + sanitizeMessageIDComponent(delivery.JobID) + "@" + sanitizeMessageIDComponent(t.config.EHLOHostname) + ">"
}

// connectTimeout bounds connection establishment, including the TLS handshake
// and authentication that follow it.
func (c SMTPConfig) connectTimeout() time.Duration {
	if c.ConnectTimeoutSeconds <= 0 {
		return 10 * time.Second
	}
	return time.Duration(c.ConnectTimeoutSeconds) * time.Second
}

// readTimeout bounds every read from the submission server.
func (c SMTPConfig) readTimeout() time.Duration {
	if c.ReadTimeoutSeconds <= 0 {
		return 30 * time.Second
	}
	return time.Duration(c.ReadTimeoutSeconds) * time.Second
}

// writeTimeout bounds every write to the submission server.
func (c SMTPConfig) writeTimeout() time.Duration {
	if c.WriteTimeoutSeconds <= 0 {
		return 30 * time.Second
	}
	return time.Duration(c.WriteTimeoutSeconds) * time.Second
}

// alternatives encodes the text and HTML alternatives.
func alternatives(delivery Delivery) ([]byte, string, error) {
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for _, alternative := range []struct{ contentType, value string }{
		{"text/plain; charset=utf-8", delivery.Text},
		{"text/html; charset=utf-8", delivery.HTML},
	} {
		header := textproto.MIMEHeader{}
		header.Set("Content-Type", alternative.contentType)
		header.Set("Content-Transfer-Encoding", "quoted-printable")
		part, err := writer.CreatePart(header)
		if err != nil {
			return nil, "", fmt.Errorf("create system mail alternative: %w", err)
		}
		encoder := quotedprintable.NewWriter(part)
		if _, err := encoder.Write([]byte(alternative.value)); err != nil {
			return nil, "", fmt.Errorf("encode system mail alternative: %w", err)
		}
		if err := encoder.Close(); err != nil {
			return nil, "", fmt.Errorf("close system mail alternative: %w", err)
		}
	}
	if err := writer.Close(); err != nil {
		return nil, "", fmt.Errorf("close system mail body: %w", err)
	}
	return body.Bytes(), writer.Boundary(), nil
}

// writeHeader writes one header and refuses a value that could end the header
// block. Subjects are already checked by the renderer; this covers every other
// value, including the recipient.
func writeHeader(message *bytes.Buffer, name, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("system mail header %q must not contain a line break", name)
	}
	message.WriteString(name)
	message.WriteString(": ")
	message.WriteString(value)
	message.WriteString("\r\n")
	return nil
}

// encodeSubject leaves an ASCII subject alone and RFC 2047 encodes one that
// contains non-ASCII characters, so a workspace name in another script still
// renders correctly in the client.
func encodeSubject(subject string) string {
	for _, r := range subject {
		if r > 127 {
			return mime.QEncoding.Encode("utf-8", subject)
		}
	}
	return subject
}

// sanitizeMessageIDComponent keeps a Message-ID component inside the characters
// an addr-spec allows.
func sanitizeMessageIDComponent(value string) string {
	var builder strings.Builder
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			builder.WriteRune(r)
		default:
			builder.WriteByte('-')
		}
	}
	sanitized := strings.Trim(builder.String(), "-")
	if sanitized == "" {
		return "system-mail"
	}
	return sanitized
}

// deliveryError carries the retry decision the queue needs. The category is a
// bounded, loggable value; the cause is never a credential.
type deliveryError struct {
	category  string
	retryable bool
	cause     error
}

// Error implements the error interface and reports the operation failure.
func (e *deliveryError) Error() string { return e.cause.Error() }

// Unwrap returns the underlying cause of the operation failure.
func (e *deliveryError) Unwrap() error { return e.cause }

// ErrorCategory reports the loggable category of a delivery failure. It reads
// the transport's classified error when there is one and raven's own failure
// types otherwise, so a transport that returns a raw submission error still
// yields a useful category.
func ErrorCategory(err error) string {
	var deliveryErr *deliveryError
	if errors.As(err, &deliveryErr) {
		return deliveryErr.category
	}
	var smtpErr *ravenclient.SMTPError
	switch {
	case errors.As(err, &smtpErr):
		if smtpErr.IsPermanent() {
			return "smtp_permanent"
		}
		return "smtp_transient"
	case errors.Is(err, ravenclient.ErrRequireTLSNotSupported), errors.Is(err, ravenclient.ErrTLSNotSupported):
		return "tls_required"
	case errors.Is(err, ravenclient.ErrAuthFailed):
		return "auth_failed"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	}
	return "internal"
}

// Retryable reports whether the queue should try again. A failure it cannot
// classify is retried, because an unknown failure is more likely to be
// transient than a message nobody will ever accept.
func Retryable(err error) bool {
	var deliveryErr *deliveryError
	if errors.As(err, &deliveryErr) {
		return deliveryErr.retryable
	}
	var smtpErr *ravenclient.SMTPError
	switch {
	case errors.As(err, &smtpErr):
		return !smtpErr.IsPermanent()
	case errors.Is(err, ravenclient.ErrRequireTLSNotSupported), errors.Is(err, ravenclient.ErrTLSNotSupported):
		return false
	case errors.Is(err, ravenclient.ErrAuthFailed):
		return false
	}
	return true
}

// classifyError turns a submission failure into a retry decision. A permanent
// reply is never retried, because repeating it would only repeat the rejection.
func classifyError(err error) error {
	category := "internal"
	retryable := true
	var smtpErr *ravenclient.SMTPError
	switch {
	case errors.As(err, &smtpErr):
		category = "smtp_transient"
		if smtpErr.IsPermanent() {
			category = "smtp_permanent"
			retryable = false
		}
	case errors.Is(err, ravenclient.ErrRequireTLSNotSupported), errors.Is(err, ravenclient.ErrTLSNotSupported):
		category = "tls_required"
		retryable = false
	case errors.Is(err, ravenclient.ErrAuthFailed):
		category = "auth_failed"
		retryable = false
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		category = "timeout"
	}
	return &deliveryError{category: category, retryable: retryable, cause: err}
}
