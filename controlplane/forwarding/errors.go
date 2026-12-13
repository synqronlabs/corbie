// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package forwarding

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The forwarding resource's domain errors.
var (
	// ErrNotFound is a forward destination the workspace does not have.
	ErrNotFound = errors.New("forwarding: not found")
	// ErrPendingNotFound is a platform verification of a destination that is missing or already
	// verified; the update only matches a pending row.
	ErrPendingNotFound = errors.New("forwarding: pending destination not found")
	// ErrAlreadyExists is a destination_ref the workspace already uses.
	ErrAlreadyExists = errors.New("forwarding: destination_ref already exists")
	// ErrAddressExists is an email_address another of the workspace's destinations already uses.
	ErrAddressExists = errors.New("forwarding: email_address already exists")
	// ErrReferenced is a delete of a destination a published routing script still names.
	ErrReferenced = errors.New("forwarding: referenced by a published routing script")
	// ErrAlreadyVerified is a verification request for a destination that is already verified.
	ErrAlreadyVerified = errors.New("forwarding: already verified")
	// ErrVerificationCooldown is a verification request that follows the previous one too closely.
	ErrVerificationCooldown = errors.New("forwarding: verification cooldown is active")
	// ErrVerificationRateLimited is a verification request past the workspace's mail limit.
	ErrVerificationRateLimited = errors.New("forwarding: verification rate limit exceeded")
	// ErrVerificationUnavailable is a verification request when no mail can be sent.
	ErrVerificationUnavailable = errors.New("forwarding: verification mail is not configured")
	// ErrPlatformAdminRequired is a platform verification with no platform administrator identity.
	ErrPlatformAdminRequired = errors.New("forwarding: platform administrator identity is required")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "smtp_forward_destination_not_found", Detail: "SMTP forward destination not found"},
	{Err: ErrPendingNotFound, Status: http.StatusNotFound, Code: "smtp_forward_destination_not_found", Detail: "pending SMTP forward destination not found"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "smtp_forward_destination_already_exists", Detail: "destination_ref already exists for this workspace"},
	{Err: ErrAddressExists, Status: http.StatusConflict, Code: "smtp_forward_destination_address_exists", Detail: "email_address already exists for this workspace"},
	{Err: ErrReferenced, Status: http.StatusConflict, Code: "smtp_forward_destination_referenced", Detail: "referenced SMTP forward destinations cannot be deleted"},
	{Err: ErrAlreadyVerified, Status: http.StatusConflict, Code: "smtp_forward_destination_verified", Detail: "the SMTP forward destination is already verified"},
	{Err: ErrVerificationCooldown, Status: http.StatusTooManyRequests, Code: "smtp_forward_verification_cooldown", Detail: "wait before requesting another verification email"},
	{Err: ErrVerificationRateLimited, Status: http.StatusTooManyRequests, Code: "smtp_forward_verification_rate_limited", Detail: "the workspace verification email limit has been reached"},
	{Err: ErrVerificationUnavailable, Status: http.StatusServiceUnavailable, Code: "smtp_forward_verification_unavailable", Detail: "verification email delivery is not configured"},
	{Err: ErrPlatformAdminRequired, Status: http.StatusForbidden, Code: "platform_admin_required", Detail: "platform administrator identity is required"},
}
