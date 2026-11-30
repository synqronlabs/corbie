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

	sdkmail "github.com/synqronlabs/mxraven-go/mail"
	ravenmail "github.com/synqronlabs/raven/mail"

	"corbie.sh/mail/mailaddr"
)

// Transport delivers one rendered system message.
//
// A nil return means the submission service accepted the message for delivery.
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
	// the same message reuses it and the submission service can de-duplicate.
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
	Host                  string
	Port                  int
	TLSMode               string
	EHLOHostname          string
	FromAddress           string
	ReplyToAddress        string
	Username              string
	Password              string
	ConnectTimeoutSeconds int
	ReadTimeoutSeconds    int
	WriteTimeoutSeconds   int
}

// SMTPTransport submits system mail through an authenticated STARTTLS
// connection to the platform's own submission service.
type SMTPTransport struct {
	client  *sdkmail.Client
	config  SMTPConfig
	from    ravenmail.MailboxAddress
	replyTo ravenmail.MailboxAddress
}

// NewSMTPTransport builds the transport on the SDK submission client.
//
// The SDK client always negotiates STARTTLS and marks the dialer as requiring
// TLS, so implicit TLS is not offered here; a configuration asking for it is
// rejected instead of silently connecting in a mode the operator did not
// choose.
func NewSMTPTransport(config SMTPConfig) (*SMTPTransport, error) {
	if strings.TrimSpace(config.Host) == "" {
		return nil, fmt.Errorf("system mail host is required")
	}
	if config.Port < 1 || config.Port > 65535 {
		return nil, fmt.Errorf("system mail port must be between 1 and 65535")
	}
	if config.TLSMode != "starttls_required" {
		return nil, fmt.Errorf("system mail tls mode must be starttls_required: the SDK submission client negotiates STARTTLS and cannot connect with implicit TLS")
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

	client, err := sdkmail.New(
		sdkmail.WithAddress(strings.TrimSpace(config.Host), config.Port),
		sdkmail.WithCredentials(strings.TrimSpace(config.Username), config.Password),
		sdkmail.WithLocalName(strings.TrimSpace(config.EHLOHostname)),
		sdkmail.WithConnectTimeout(config.connectTimeout()),
		sdkmail.WithTLSConfig(&tls.Config{
			MinVersion: tls.VersionTLS12,
			ServerName: strings.TrimSpace(config.Host),
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("create system mail submission client: %w", err)
	}
	return &SMTPTransport{client: client, config: config, from: from, replyTo: replyTo}, nil
}

// Close releases the transport's pooled connections.
func (t *SMTPTransport) Close() error {
	return t.client.Close()
}

// Deliver renders the delivery into an RFC 5322 multipart/alternative message
// and submits it over the authenticated STARTTLS session, requesting no SMTP
// extension of the recipient.
func (t *SMTPTransport) Deliver(ctx context.Context, delivery Delivery) error {
	if strings.TrimSpace(delivery.Recipient) == "" {
		return &deliveryError{category: "invalid_recipient", retryable: false, cause: errors.New("system mail recipient is required")}
	}
	if _, err := mailaddr.ParseMailbox(delivery.Recipient); err != nil {
		return &deliveryError{category: "invalid_recipient", retryable: false, cause: fmt.Errorf("parse system mail recipient: %w", err)}
	}
	raw, err := t.buildMessage(delivery)
	if err != nil {
		return &deliveryError{category: "message_build", retryable: false, cause: err}
	}

	ctx, cancel := context.WithTimeout(ctx, t.config.sendTimeout())
	defer cancel()

	result, sendErr := t.client.SendRaw(ctx, t.envelope(delivery), bytes.NewReader(raw))
	return submissionOutcome(result, sendErr)
}

// submissionOutcome decides whether a submission counted.
//
// A nil result without an error is not success: the SDK documents that a nil
// result means no reply was recorded, so completing the job there would report
// a delivery nobody observed. It is retryable, because the next attempt may
// well get a reply.
func submissionOutcome(result *sdkmail.Result, sendErr error) error {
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
	for _, recipient := range rejectedRecipients(result) {
		return classifyError(recipient)
	}
	return nil
}

// envelope builds the SMTP envelope. It requests no SMTP extension from the
// recipient: REQUIRETLS (RFC 8689) and DELIVERBY (RFC 2852) may only be sent
// when the receiving server advertises them, and public mailbox providers
// advertise neither, so asking for them fails the delivery before MAIL FROM is
// issued. Transport security on the submission hop is still mandatory, because
// the client negotiates STARTTLS and refuses to proceed without it.
func (t *SMTPTransport) envelope(delivery Delivery) sdkmail.Envelope {
	return sdkmail.Envelope{
		From: t.from.String(),
		To:   []string{delivery.Recipient},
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

// connectTimeout bounds connection establishment. The SDK applies it to the
// dial, so a relay that accepts a TCP connection and then stalls is still
// bounded by the send timeout.
func (c SMTPConfig) connectTimeout() time.Duration {
	if c.ConnectTimeoutSeconds <= 0 {
		return 10 * time.Second
	}
	return time.Duration(c.ConnectTimeoutSeconds) * time.Second
}

// defaultSendTimeout bounds one delivery when no phase timeout is configured,
// so a stalled relay can never pin a queue worker indefinitely.
const defaultSendTimeout = 60 * time.Second

// sendTimeout bounds one delivery. The SDK client has no separate read or write
// deadline, so the configured phases bound the whole transaction instead, and
// an unconfigured transport falls back to the default rather than running
// unbounded.
func (c SMTPConfig) sendTimeout() time.Duration {
	total := c.ConnectTimeoutSeconds + c.ReadTimeoutSeconds + c.WriteTimeoutSeconds
	if total <= 0 {
		return defaultSendTimeout
	}
	return time.Duration(total) * time.Second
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

// rejectedRecipients returns the per-recipient rejection errors, so a partially
// accepted submission is never reported as delivered.
func rejectedRecipients(result *sdkmail.Result) []error {
	if result == nil {
		return nil
	}
	rejected := make([]error, 0, len(result.Recipients))
	for _, recipient := range result.Recipients {
		if recipient.Accepted {
			continue
		}
		if recipient.Error != nil {
			rejected = append(rejected, recipient.Error)
			continue
		}
		rejected = append(rejected, fmt.Errorf("system mail recipient %q was rejected without a reason", recipient.Address))
	}
	return rejected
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
// the transport's classified error when there is one and the SDK's own failure
// types otherwise, so a transport that returns a raw submission error still
// yields a useful category.
func ErrorCategory(err error) string {
	var deliveryErr *deliveryError
	if errors.As(err, &deliveryErr) {
		return deliveryErr.category
	}
	var smtpErr *sdkmail.SMTPError
	switch {
	case errors.As(err, &smtpErr):
		if smtpErr.Permanent() {
			return "smtp_permanent"
		}
		return "smtp_transient"
	case errors.Is(err, sdkmail.ErrDeliveryByUnsupported):
		return "deliverby_unsupported"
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
	var smtpErr *sdkmail.SMTPError
	switch {
	case errors.As(err, &smtpErr):
		return !smtpErr.Permanent()
	case errors.Is(err, sdkmail.ErrDeliveryByUnsupported):
		return false
	}
	return true
}

// classifyError turns a submission failure into a retry decision. A permanent
// reply is never retried, because repeating it would only repeat the rejection.
func classifyError(err error) error {
	category := "internal"
	retryable := true
	var smtpErr *sdkmail.SMTPError
	switch {
	case errors.As(err, &smtpErr):
		category = "smtp_transient"
		if smtpErr.Permanent() {
			category = "smtp_permanent"
			retryable = false
		}
	case errors.Is(err, sdkmail.ErrDeliveryByUnsupported):
		category = "deliverby_unsupported"
		retryable = false
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		category = "timeout"
	}
	return &deliveryError{category: category, retryable: retryable, cause: err}
}
