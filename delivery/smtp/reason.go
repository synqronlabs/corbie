// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import "slices"

// DeliveryReason is a bounded, machine-readable classification of a delivery
// outcome. Values are stable identifiers safe for log fields, span attributes,
// and metric labels: they never contain remote response text, recipient
// addresses, host names, paths, or other unbounded values.
//
// Hashing a remote SMTP reply keeps logs safe but leaves an operator unable to
// explain why a delivery failed. The reason restores that explanation without
// exposing the reply itself. Keep the set bounded; it is used as a metric label
// and as a stable filter for delivery-failure investigation.
type DeliveryReason string

// ReasonDelivered marks a message accepted by the remote MTA.
const ReasonDelivered DeliveryReason = "delivered"

// Remote SMTP reply classification: a reply code the destination returned.
const (
	ReasonSMTPTransient      DeliveryReason = "smtp_transient"
	ReasonSMTPPermanent      DeliveryReason = "smtp_permanent"
	ReasonRecipientTransient DeliveryReason = "recipient_transient"
	ReasonRecipientPermanent DeliveryReason = "recipient_permanent"
)

// Local transport failure classification: no usable SMTP reply was received.
const (
	ReasonNetworkFailure   DeliveryReason = "network_failure"
	ReasonConnectFailure   DeliveryReason = "connect_failure"
	ReasonTimeout          DeliveryReason = "timeout"
	ReasonTLSFailure       DeliveryReason = "tls_failure"
	ReasonDNSFailure       DeliveryReason = "dns_failure"
	ReasonDNSTemporary     DeliveryReason = "dns_temporary"
	ReasonDeliveryDeferred DeliveryReason = "delivery_deferred"
	ReasonDeliveryFailed   DeliveryReason = "delivery_failed"
	ReasonMTASTSPolicy     DeliveryReason = "mta_sts_policy"
	ReasonDANEFailure      DeliveryReason = "dane_failure"
)

// Destination resolution failures.
const (
	ReasonRecipientDomainEmpty       DeliveryReason = "recipient_domain_empty"
	ReasonNoMXRecords                DeliveryReason = "no_mx_records"
	ReasonMXAddressFailure           DeliveryReason = "mx_address_failure"
	ReasonMXNoPublicAddress          DeliveryReason = "mx_no_public_address"
	ReasonMXAddressFamilyUnsupported DeliveryReason = "mx_address_family_unsupported"
	ReasonUnsupportedTarget          DeliveryReason = "unsupported_target"
)

// Mandatory remote extensions the destination did not offer.
const (
	ReasonExtensionSMTPUTF8     DeliveryReason = "extension_smtputf8"
	ReasonExtension8BitMIME     DeliveryReason = "extension_8bitmime"
	ReasonExtensionBinaryMIME   DeliveryReason = "extension_binarymime"
	ReasonExtensionChunking     DeliveryReason = "extension_chunking"
	ReasonExtensionUnsupported  DeliveryReason = "extension_unsupported"
	ReasonRequireTLSUnsupported DeliveryReason = "require_tls_unsupported"
	ReasonDeliveryByUnsupported DeliveryReason = "delivery_by_unsupported"
)

// Throttling and capacity limits.
const (
	ReasonDestinationThrottled DeliveryReason = "destination_throttled"
	ReasonSourceCapacity       DeliveryReason = "source_capacity"
)

// Local task, message, and policy failures.
const (
	ReasonUnreadableMessage   DeliveryReason = "unreadable_message"
	ReasonInvalidTask         DeliveryReason = "invalid_task"
	ReasonTaskExpired         DeliveryReason = "task_expired"
	ReasonTenantSuspended     DeliveryReason = "tenant_suspended"
	ReasonAbusePaused         DeliveryReason = "abuse_paused"
	ReasonRecipientSuppressed DeliveryReason = "recipient_suppressed"
	ReasonAccessHold          DeliveryReason = "access_hold"
	ReasonOutboundHold        DeliveryReason = "outbound_hold"
	ReasonLocalFailure        DeliveryReason = "local_failure"
	ReasonPoolDenied          DeliveryReason = "pool_denied"
)

// deliveryReasonForResult returns the bounded reason for a delivery attempt. It
// falls back to a status- and reply-code-derived value when the transport did
// not classify the outcome itself.
func deliveryReasonForResult(result DeliveryResult) DeliveryReason {
	if result.Reason != "" {
		return result.Reason
	}
	switch {
	case result.Status == DeliveryStatusDelivered:
		return ReasonDelivered
	case result.SMTPCode >= 500:
		return ReasonSMTPPermanent
	case result.SMTPCode >= 400:
		return ReasonSMTPTransient
	case result.Status == DeliveryStatusFailed:
		return ReasonDeliveryFailed
	default:
		return ReasonDeliveryDeferred
	}
}

// DominantReason returns the most informative reason for a delivery result that
// may span several attempts. A destination throttle or capacity defer is a
// consequence of the attempts that preceded it, so the most recent concrete
// attempt reason takes precedence over it; the result's own reason is the
// fallback when no attempt is more specific.
func DominantReason(result DeliveryResult) DeliveryReason {
	for _, v := range slices.Backward(result.Attempts) {
		if reason := v.Reason; IsConcreteReason(reason) {
			return reason
		}
	}
	return deliveryReasonForResult(result)
}

// IsConcreteReason reports whether a reason names a cause rather than a
// throttle, capacity, or generic fallback that a later attempt could produce as
// a consequence.
func IsConcreteReason(reason DeliveryReason) bool {
	switch reason {
	case "", ReasonDestinationThrottled, ReasonSourceCapacity, ReasonDeliveryDeferred, ReasonDeliveryFailed:
		return false
	default:
		return true
	}
}

// ReasonForOutcome maps a processing outcome to a reason when a branch did not
// set a more specific one.
func ReasonForOutcome(outcome string) DeliveryReason {
	switch outcome {
	case "delivered":
		return ReasonDelivered
	case "expired":
		return ReasonTaskExpired
	case "invalid":
		return ReasonInvalidTask
	case "suppressed":
		return ReasonRecipientSuppressed
	case "deferred":
		return ReasonDeliveryDeferred
	default:
		return ReasonDeliveryFailed
	}
}
