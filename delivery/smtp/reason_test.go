// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	ravenclient "github.com/synqronlabs/raven/client"
)

type timeoutNetworkError struct{}

func (timeoutNetworkError) Error() string   { return "i/o timeout" }
func (timeoutNetworkError) Timeout() bool   { return true }
func (timeoutNetworkError) Temporary() bool { return true }

func TestClassifySendErrorReasons(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want DeliveryReason
	}{
		{name: "smtputf8", err: errMissingSMTPUTF8, want: ReasonExtensionSMTPUTF8},
		{name: "8bitmime", err: errMissing8BitMIME, want: ReasonExtension8BitMIME},
		{name: "binarymime", err: errMissingBinaryMIME, want: ReasonExtensionBinaryMIME},
		{name: "chunking", err: errMissingChunking, want: ReasonExtensionChunking},
		{name: "unknown extension", err: ravenclient.ErrExtensionNotSupported, want: ReasonExtensionUnsupported},
		{name: "requiretls", err: ravenclient.ErrRequireTLSNotSupported, want: ReasonRequireTLSUnsupported},
		{name: "deliveryby", err: ravenclient.ErrDeliveryByNotSupported, want: ReasonDeliveryByUnsupported},
		{name: "smtp permanent", err: &ravenclient.SMTPError{Code: 550, EnhancedCode: "5.1.1"}, want: ReasonSMTPPermanent},
		{name: "smtp transient", err: &ravenclient.SMTPError{Code: 450, EnhancedCode: "4.2.0"}, want: ReasonSMTPTransient},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			result := classifySendError(test.err, nil)
			assert.Equal(t, test.want, result.Reason)
		})
	}
}

// TestClassifySendErrorPreservesRequireTLSSMTPCode covers the error raven
// returns when an envelope sets REQUIRETLS but the session is not encrypted: it
// joins ErrRequireTLSNotSupported with the 550 5.7.30 SMTPError. The sentinel
// decides the reason, but the remote code must survive into the delivery result
// so the bounce DSN and the attempt history carry it.
func TestClassifySendErrorPreservesRequireTLSSMTPCode(t *testing.T) {
	err := errors.Join(ravenclient.ErrRequireTLSNotSupported, &ravenclient.SMTPError{
		Code:         550,
		EnhancedCode: "5.7.30",
		Message:      "REQUIRETLS requires an active TLS session",
	})

	result := classifySendError(err, nil)

	assert.Equal(t, DeliveryStatusFailed, result.Status)
	assert.Equal(t, ReasonRequireTLSUnsupported, result.Reason)
	assert.Equal(t, 550, result.SMTPCode)
	assert.Equal(t, "5.7.30", result.EnhancedCode)
	assert.Equal(t, "REQUIRETLS requires an active TLS session", result.Message)
}

func TestClassifyNetworkErrorReasons(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want DeliveryReason
	}{
		{name: "nil", err: nil, want: ReasonDeliveryFailed},
		{name: "deadline", err: context.DeadlineExceeded, want: ReasonTimeout},
		{name: "cancelled", err: context.Canceled, want: ReasonDeliveryFailed},
		{name: "net timeout", err: timeoutNetworkError{}, want: ReasonTimeout},
		{name: "dns temporary", err: &net.DNSError{IsTemporary: true}, want: ReasonDNSTemporary},
		{name: "dns permanent", err: &net.DNSError{}, want: ReasonDNSFailure},
		{name: "dial", err: &net.OpError{Op: "dial"}, want: ReasonConnectFailure},
		{name: "tls record", err: tls.RecordHeaderError{Msg: "first record does not look like a TLS handshake"}, want: ReasonTLSFailure},
		{name: "opaque", err: errors.New("boom"), want: ReasonNetworkFailure},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, classifyNetworkError(test.err))
		})
	}
}

func TestDeliveryReasonForResult(t *testing.T) {
	tests := []struct {
		name   string
		result DeliveryResult
		want   DeliveryReason
	}{
		{name: "explicit reason wins", result: DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonExtensionSMTPUTF8}, want: ReasonExtensionSMTPUTF8},
		{name: "delivered", result: DeliveryResult{Status: DeliveryStatusDelivered}, want: ReasonDelivered},
		{name: "permanent reply", result: DeliveryResult{Status: DeliveryStatusFailed, SMTPCode: 550}, want: ReasonSMTPPermanent},
		{name: "transient reply", result: DeliveryResult{Status: DeliveryStatusDeferred, SMTPCode: 450}, want: ReasonSMTPTransient},
		{name: "failed without reply", result: DeliveryResult{Status: DeliveryStatusFailed}, want: ReasonDeliveryFailed},
		{name: "deferred without reply", result: DeliveryResult{Status: DeliveryStatusDeferred}, want: ReasonDeliveryDeferred},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, deliveryReasonForResult(test.result))
		})
	}
}

func TestDominantReasonPrefersConcreteAttempt(t *testing.T) {
	tests := []struct {
		name   string
		result DeliveryResult
		want   DeliveryReason
	}{
		{
			name: "throttle after a transient send surfaces the send reason",
			result: DeliveryResult{
				Status: DeliveryStatusDeferred,
				Reason: ReasonDestinationThrottled,
				Attempts: []DeliveryAttempt{
					{Host: "mx.example.test", Status: DeliveryStatusDeferred, Reason: ReasonSMTPTransient, SMTPCode: 451, EnhancedCode: "4.7.1"},
					{Host: "mx2.example.test", Status: DeliveryStatusDeferred, Reason: ReasonDestinationThrottled},
				},
			},
			want: ReasonSMTPTransient,
		},
		{
			name: "all attempts throttled falls back to the final reason",
			result: DeliveryResult{
				Status: DeliveryStatusDeferred,
				Reason: ReasonDestinationThrottled,
				Attempts: []DeliveryAttempt{
					{Host: "mx.example.test", Status: DeliveryStatusDeferred, Reason: ReasonDestinationThrottled},
					{Host: "mx2.example.test", Status: DeliveryStatusDeferred, Reason: ReasonDestinationThrottled},
				},
			},
			want: ReasonDestinationThrottled,
		},
		{
			name: "delivered after an earlier transient",
			result: DeliveryResult{
				Status: DeliveryStatusDelivered,
				Reason: ReasonDelivered,
				Attempts: []DeliveryAttempt{
					{Host: "mx.example.test", Status: DeliveryStatusDeferred, Reason: ReasonSMTPTransient},
					{Host: "mx2.example.test", Status: DeliveryStatusDelivered, Reason: ReasonDelivered, SMTPCode: 250},
				},
			},
			want: ReasonDelivered,
		},
		{
			name:   "no attempts uses the final reason",
			result: DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonExtensionSMTPUTF8},
			want:   ReasonExtensionSMTPUTF8,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.want, DominantReason(test.result))
		})
	}
}

func TestReasonForOutcome(t *testing.T) {
	tests := []struct {
		outcome string
		want    DeliveryReason
	}{
		{outcome: "delivered", want: ReasonDelivered},
		{outcome: "expired", want: ReasonTaskExpired},
		{outcome: "invalid", want: ReasonInvalidTask},
		{outcome: "suppressed", want: ReasonRecipientSuppressed},
		{outcome: "deferred", want: ReasonDeliveryDeferred},
		{outcome: "failed", want: ReasonDeliveryFailed},
	}

	for _, test := range tests {
		t.Run(test.outcome, func(t *testing.T) {
			assert.Equal(t, test.want, ReasonForOutcome(test.outcome))
		})
	}
}
