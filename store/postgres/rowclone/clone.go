// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package rowclone

import (
	"bytes"

	db "corbie.sh/store/postgres/gen"
)

// ListenerCredentials returns a shallow copy of listener credential rows so callers cannot mutate
// the source slice. A nil input yields nil.
func ListenerCredentials(keys []db.ListenerCredential) []db.ListenerCredential {
	if keys == nil {
		return nil
	}

	cloned := make([]db.ListenerCredential, len(keys))
	copy(cloned, keys)
	return cloned
}

// AutoReplyTemplate deep-copies an auto-reply template row, cloning nullable
// bodies, headers, and flags so the copy shares no mutable state.
func AutoReplyTemplate(template db.AutoReplyTemplate) db.AutoReplyTemplate {
	cloned := template
	cloned.TextBody = stringPtr(template.TextBody)
	cloned.HtmlBody = stringPtr(template.HtmlBody)
	cloned.Headers = bytes.Clone(template.Headers)
	cloned.IsActive = boolPtr(template.IsActive)
	return cloned
}

// Domain deep-copies a domain row, cloning nullable verification and status
// fields so the copy shares no mutable state.
func Domain(domain db.Domain) db.Domain {
	cloned := domain
	cloned.DkimActiveSelector = stringPtr(domain.DkimActiveSelector)
	cloned.SpfVerified = boolPtr(domain.SpfVerified)
	cloned.DkimVerified = boolPtr(domain.DkimVerified)
	cloned.DmarcVerified = boolPtr(domain.DmarcVerified)
	cloned.Status = stringPtr(domain.Status)
	return cloned
}

// InboundRoute deep-copies an inbound route row, cloning nullable verification
// state so the copy shares no mutable state.
func InboundRoute(route db.InboundRoute) db.InboundRoute {
	cloned := route
	cloned.IsVerified = boolPtr(route.IsVerified)
	return cloned
}

// IPPools returns a shallow copy of IP pool rows so callers cannot mutate the
// source slice. A nil input yields nil.
func IPPools(pools []db.ListIPPoolsByStreamTypeRow) []db.ListIPPoolsByStreamTypeRow {
	if pools == nil {
		return nil
	}

	cloned := make([]db.ListIPPoolsByStreamTypeRow, len(pools))
	copy(cloned, pools)
	return cloned
}

// SMTPForwardDestination deep-copies a forward destination row, cloning its
// nullable verification fields so the copy shares no mutable state.
func SMTPForwardDestination(destination db.SmtpForwardDestination) db.SmtpForwardDestination {
	cloned := destination
	cloned.VerificationMethod = stringPtr(destination.VerificationMethod)
	cloned.VerifiedByPrincipalID = stringPtr(destination.VerifiedByPrincipalID)
	cloned.VerificationReason = stringPtr(destination.VerificationReason)
	return cloned
}

// Listener copies a listener row. Every field is a value, so the copy shares
// no mutable state.
func Listener(listener db.Listener) db.Listener {
	return listener
}

func boolPtr(value *bool) *bool {
	if value == nil {
		return nil
	}

	cloned := *value
	return &cloned
}

func stringPtr(value *string) *string {
	if value == nil {
		return nil
	}

	cloned := *value
	return &cloned
}
