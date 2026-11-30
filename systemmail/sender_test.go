package systemmail

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdkmail "github.com/synqronlabs/mxraven-go/mail"
)

const testSubmissionSecret = "super-secret-submission-password"

func testTransport(t *testing.T) *SMTPTransport {
	t.Helper()
	transport, err := NewSMTPTransport(testConfig())
	require.NoError(t, err)
	return transport
}

func testConfig() SMTPConfig {
	return SMTPConfig{
		Host:                  "smtp.example.test",
		Port:                  587,
		TLSMode:               "starttls_required",
		EHLOHostname:          "control-plane.example.test",
		FromAddress:           "Corbie <notify@example.test>",
		ReplyToAddress:        "Support <support@example.test>",
		Username:              "cb_tx_ab12cd34ef56",
		Password:              testSubmissionSecret,
		ConnectTimeoutSeconds: 10,
		ReadTimeoutSeconds:    30,
		WriteTimeoutSeconds:   30,
	}
}

func testDelivery() Delivery {
	return Delivery{
		JobID:     "01a15880-4788-70da-ab78-5abaad04457d",
		Kind:      "domain_verified",
		Recipient: "owner@example.test",
		Subject:   "northwind.example is verified",
		HTML:      "<!doctype html><html lang=\"en\"><body><p>Hello</p></body></html>",
		Text:      "Hello\n\nnorthwind.example is verified\n",
	}
}

// TestEnvelopeRequestsNoRecipientExtensions pins the defect that made the first
// real delivery fail: REQUIRETLS (RFC 8689) and DELIVERBY (RFC 2852) may only
// be requested when the receiving server advertises them, and public mailbox
// providers advertise neither, so the client fails the delivery with a
// synthesized 550 5.7.30 before MAIL FROM. The submission hop still requires
// STARTTLS.
func TestEnvelopeRequestsNoRecipientExtensions(t *testing.T) {
	transport := testTransport(t)
	envelope := transport.envelope(testDelivery())

	require.False(t, envelope.RequireTLS, "REQUIRETLS cannot be required of a recipient that does not advertise it")
	require.Nil(t, envelope.DeliveryBy, "DELIVERBY cannot be requested of a recipient that does not advertise it")
	require.Equal(t, "notify@example.test", envelope.From)
	require.Equal(t, []string{"owner@example.test"}, envelope.To)
}

func TestTransportValidatesWithoutOptionalSettings(t *testing.T) {
	config := testConfig()
	config.ConnectTimeoutSeconds = 0
	config.ReadTimeoutSeconds = 0
	config.WriteTimeoutSeconds = 0
	transport, err := NewSMTPTransport(config)
	require.NoError(t, err)

	envelope := transport.envelope(testDelivery())
	require.False(t, envelope.RequireTLS)
	require.Nil(t, envelope.DeliveryBy, "an unset window must not request DELIVERBY")
}

func TestMessageIsMultipartAlternative(t *testing.T) {
	transport := testTransport(t)
	delivery := testDelivery()

	raw, err := transport.buildMessage(delivery)
	require.NoError(t, err)

	parsed, err := mail.ReadMessage(bytes.NewReader(raw))
	require.NoError(t, err)
	require.Equal(t, "notify@example.test", mustAddress(t, parsed.Header.Get("From")))
	require.Equal(t, "owner@example.test", mustAddress(t, parsed.Header.Get("To")))
	require.Equal(t, "support@example.test", mustAddress(t, parsed.Header.Get("Reply-To")))
	require.Equal(t, delivery.Subject, parsed.Header.Get("Subject"))
	require.Equal(t, "auto-generated", parsed.Header.Get("Auto-Submitted"))
	require.Equal(t, delivery.Kind, parsed.Header.Get("X-Corbie-System-Mail-Kind"))
	require.Equal(t, "<01a15880-4788-70da-ab78-5abaad04457d@control-plane.example.test>", parsed.Header.Get("Message-ID"))
	require.NotEmpty(t, parsed.Header.Get("Date"))

	mediaType, params, err := mime.ParseMediaType(parsed.Header.Get("Content-Type"))
	require.NoError(t, err)
	require.Equal(t, "multipart/alternative", mediaType)

	parts := readAlternatives(t, parsed.Body, params["boundary"])
	require.Len(t, parts, 2, "every message carries a text and an HTML alternative")
	require.Equal(t, "text/plain; charset=utf-8", parts[0].contentType)
	require.Equal(t, delivery.Text, normalizeCRLF(parts[0].body))
	require.Equal(t, "text/html; charset=utf-8", parts[1].contentType)
	require.Equal(t, delivery.HTML, normalizeCRLF(parts[1].body))
}

func TestSubjectEncodedForNonASCII(t *testing.T) {
	transport := testTransport(t)
	delivery := testDelivery()
	delivery.Subject = "Arbeitsbereich »Grün« ist bereit"

	raw, err := transport.buildMessage(delivery)
	require.NoError(t, err)
	parsed, err := mail.ReadMessage(bytes.NewReader(raw))
	require.NoError(t, err)

	// net/mail does not decode a non-address header, so the raw value is the
	// encoded form and the decoded form is what the client displays.
	require.Contains(t, parsed.Header.Get("Subject"), "=?utf-8?")
	decoder := new(mime.WordDecoder)
	decoded, err := decoder.DecodeHeader(parsed.Header.Get("Subject"))
	require.NoError(t, err)
	require.Equal(t, delivery.Subject, decoded)
}

func TestMessageIDIsStablePerJob(t *testing.T) {
	transport := testTransport(t)
	delivery := testDelivery()

	first, err := transport.buildMessage(delivery)
	require.NoError(t, err)
	second, err := transport.buildMessage(delivery)
	require.NoError(t, err)

	require.Equal(t, headerValue(t, first, "Message-ID"), headerValue(t, second, "Message-ID"),
		"a retry must reuse the Message-ID so the submission service can de-duplicate it")
}

func TestRejectsRecipientWithHeaderBreak(t *testing.T) {
	transport := testTransport(t)
	delivery := testDelivery()
	delivery.Recipient = "owner@example.test\r\nBcc: attacker@example.test"

	err := transport.Deliver(context.Background(), delivery)
	require.Error(t, err)
	require.Equal(t, "invalid_recipient", ErrorCategory(err))
	require.False(t, Retryable(err), "a malformed recipient is never retried")
}

func TestClassifyError(t *testing.T) {
	for _, testCase := range []struct {
		name          string
		err           error
		wantCategory  string
		wantRetryable bool
	}{
		{"permanent rejection", &sdkmail.SMTPError{Code: 550, EnhancedCode: "5.1.1", Message: "no such user"}, "smtp_permanent", false},
		{"transient rejection", &sdkmail.SMTPError{Code: 451, EnhancedCode: "4.3.0", Message: "try later"}, "smtp_transient", true},
		{"deliver-by unsupported", sdkmail.ErrDeliveryByUnsupported, "deliverby_unsupported", false},
		{"deadline", context.DeadlineExceeded, "timeout", true},
		{"unknown", io.ErrUnexpectedEOF, "internal", true},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			classified := classifyError(testCase.err)
			require.Equal(t, testCase.wantCategory, ErrorCategory(classified))
			require.Equal(t, testCase.wantRetryable, Retryable(classified))
			require.ErrorIs(t, classified, testCase.err, "the cause must stay inspectable")
		})
	}
}

// TestRawSubmissionErrorsClassify keeps the queue's retry decision right when a
// transport returns the submission error without wrapping it: the SMTP reply is
// what decides, not which package classified it.
func TestRawSubmissionErrorsClassify(t *testing.T) {
	permanent := &sdkmail.SMTPError{Code: 550, Message: "no such user"}
	require.Equal(t, "smtp_permanent", ErrorCategory(permanent))
	require.False(t, Retryable(permanent))

	transient := &sdkmail.SMTPError{Code: 451, Message: "try later"}
	require.Equal(t, "smtp_transient", ErrorCategory(transient))
	require.True(t, Retryable(transient))

	require.Equal(t, "deliverby_unsupported", ErrorCategory(sdkmail.ErrDeliveryByUnsupported))
	require.False(t, Retryable(sdkmail.ErrDeliveryByUnsupported))
	require.Equal(t, "timeout", ErrorCategory(context.DeadlineExceeded))
	require.True(t, Retryable(context.DeadlineExceeded))
}

func TestErrorsNeverCarryCredentials(t *testing.T) {
	classified := classifyError(&sdkmail.SMTPError{Code: 535, Message: "authentication failed"})

	require.NotContains(t, classified.Error(), testSubmissionSecret)
	require.NotContains(t, ErrorCategory(classified), testSubmissionSecret)

	// A rejected configuration must not echo the secret it was given either.
	config := testConfig()
	config.TLSMode = "implicit_tls"
	_, err := NewSMTPTransport(config)
	require.Error(t, err)
	require.NotContains(t, err.Error(), testSubmissionSecret)
	require.Contains(t, err.Error(), "implicit TLS")
}

func TestSubmissionOutcomeRequiresEvidence(t *testing.T) {
	for _, testCase := range []struct {
		name          string
		result        *sdkmail.Result
		sendErr       error
		wantErr       bool
		wantCategory  string
		wantRetryable bool
	}{
		{
			name:          "no reply recorded is not success",
			result:        nil,
			wantErr:       true,
			wantCategory:  "no_reply",
			wantRetryable: true,
		},
		{
			name:    "accepted reply succeeds",
			result:  &sdkmail.Result{Code: 250, Recipients: []sdkmail.RecipientResult{{Address: "owner@example.test", Accepted: true}}},
			wantErr: false,
		},
		{
			name:          "rejected recipient fails without retry",
			result:        &sdkmail.Result{Code: 550, Recipients: []sdkmail.RecipientResult{{Address: "owner@example.test", Accepted: false, Error: &sdkmail.SMTPError{Code: 550, Message: "no such user"}}}},
			wantErr:       true,
			wantCategory:  "smtp_permanent",
			wantRetryable: false,
		},
		{
			name:          "transport error is classified",
			result:        nil,
			sendErr:       &sdkmail.SMTPError{Code: 421, Message: "service not available"},
			wantErr:       true,
			wantCategory:  "smtp_transient",
			wantRetryable: true,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			err := submissionOutcome(testCase.result, testCase.sendErr)
			if !testCase.wantErr {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Equal(t, testCase.wantCategory, ErrorCategory(err))
			require.Equal(t, testCase.wantRetryable, Retryable(err))
		})
	}
}

func TestNewSMTPTransportValidatesConfig(t *testing.T) {
	for _, testCase := range []struct {
		name    string
		mutate  func(*SMTPConfig)
		wantErr string
	}{
		{"no host", func(c *SMTPConfig) { c.Host = "" }, "host is required"},
		{"bad port", func(c *SMTPConfig) { c.Port = 0 }, "port must be"},
		{"no ehlo", func(c *SMTPConfig) { c.EHLOHostname = "" }, "EHLO hostname is required"},
		{"bad from", func(c *SMTPConfig) { c.FromAddress = "not-a-mailbox" }, "from address"},
		{"bad reply-to", func(c *SMTPConfig) { c.ReplyToAddress = "" }, "reply-to address"},
		{"no credentials", func(c *SMTPConfig) { c.Password = "" }, "credentials are required"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			config := testConfig()
			testCase.mutate(&config)
			_, err := NewSMTPTransport(config)
			require.ErrorContains(t, err, testCase.wantErr)
		})
	}

	_, err := NewSMTPTransport(testConfig())
	require.NoError(t, err)
}

func TestSendTimeoutAlwaysBounded(t *testing.T) {
	require.Equal(t, defaultSendTimeout, SMTPConfig{}.sendTimeout(),
		"an unconfigured transport must still bound the submission")
	require.Equal(t, 70*time.Second, SMTPConfig{
		ConnectTimeoutSeconds: 10,
		ReadTimeoutSeconds:    30,
		WriteTimeoutSeconds:   30,
	}.sendTimeout())
}

// alternative is one decoded body part.
type alternative struct {
	contentType string
	body        string
}

func readAlternatives(t *testing.T, body io.Reader, boundary string) []alternative {
	t.Helper()
	reader := multipart.NewReader(body, boundary)
	var parts []alternative
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return parts
		}
		require.NoError(t, err)
		decoded, err := io.ReadAll(quotedprintable.NewReader(part))
		require.NoError(t, err)
		parts = append(parts, alternative{contentType: part.Header.Get("Content-Type"), body: string(decoded)})
	}
}

func mustAddress(t *testing.T, header string) string {
	t.Helper()
	parsed, err := mail.ParseAddress(header)
	require.NoError(t, err)
	return parsed.Address
}

func headerValue(t *testing.T, raw []byte, name string) string {
	t.Helper()
	parsed, err := mail.ReadMessage(bytes.NewReader(raw))
	require.NoError(t, err)
	return parsed.Header.Get(name)
}

func normalizeCRLF(value string) string {
	return strings.ReplaceAll(value, "\r\n", "\n")
}
