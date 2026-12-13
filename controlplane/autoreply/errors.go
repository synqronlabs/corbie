// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package autoreply

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The auto-reply template resource's domain errors.
var (
	// ErrNotFound is a template the workspace does not have, by ID or by reference.
	ErrNotFound = errors.New("autoreply: not found")
	// ErrAlreadyExists is a template reference the workspace already uses.
	ErrAlreadyExists = errors.New("autoreply: already exists")
	// ErrReferencedFromAddress is a from_address change to a template a published script references.
	ErrReferencedFromAddress = errors.New("autoreply: referenced template cannot change its from_address")
	// ErrReferencedDeactivate is a deactivation of a template a published script references.
	ErrReferencedDeactivate = errors.New("autoreply: referenced template cannot be deactivated")
	// ErrReferencedDelete is a deletion of a template a published script references.
	ErrReferencedDelete = errors.New("autoreply: referenced template cannot be deleted")
	// ErrQuotaExceeded is a creation past the workspace's auto-reply template limit.
	ErrQuotaExceeded = errors.New("autoreply: template quota exceeded")
	// ErrSenderInvalidFromAddress is a sender address that is not a mailbox.
	ErrSenderInvalidFromAddress = errors.New("autoreply: sender address is invalid")
	// ErrSenderDomainNotFound is a sender address whose domain the workspace does not own.
	ErrSenderDomainNotFound = errors.New("autoreply: sender domain is not owned by the workspace")
	// ErrSenderSendingNotEnabled is a sender domain onboarded only for inbound mail.
	ErrSenderSendingNotEnabled = errors.New("autoreply: sender domain is not enabled for sending")
	// ErrSenderDomainNotVerified is a sender domain that has not finished verification.
	ErrSenderDomainNotVerified = errors.New("autoreply: sender domain is not verified")
	// ErrSenderDKIMNotVerified is a verified sender domain without verified DKIM.
	ErrSenderDKIMNotVerified = errors.New("autoreply: sender domain is not DKIM verified")
	// ErrSenderNotReady is a sender address that cannot send for a reason with no dedicated error.
	ErrSenderNotReady = errors.New("autoreply: sender is not ready")
)

// Errors is the resource's table in the one error mapping. The codes and details are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "auto_reply_template_not_found", Detail: "auto-reply template not found"},
	{Err: ErrAlreadyExists, Status: http.StatusConflict, Code: "auto_reply_template_already_exists", Detail: "template_ref already exists for this tenant"},
	{Err: ErrReferencedFromAddress, Status: http.StatusConflict, Code: "auto_reply_template_referenced", Detail: "referenced auto-reply templates cannot change their from_address"},
	{Err: ErrReferencedDeactivate, Status: http.StatusConflict, Code: "auto_reply_template_referenced", Detail: "referenced auto-reply templates cannot be deactivated"},
	{Err: ErrReferencedDelete, Status: http.StatusConflict, Code: "auto_reply_template_referenced", Detail: "referenced auto-reply templates cannot be deleted"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "auto_reply_template_quota_exceeded", Detail: "the tenant auto-reply template quota has been reached"},
	{Err: ErrSenderInvalidFromAddress, Status: http.StatusUnprocessableEntity, Code: "auto_reply_sender_not_ready", Detail: "auto-reply from_address is invalid"},
	{Err: ErrSenderDomainNotFound, Status: http.StatusUnprocessableEntity, Code: "auto_reply_sender_not_ready", Detail: "auto-reply from_address must use an exact tenant-owned domain"},
	{Err: ErrSenderSendingNotEnabled, Status: http.StatusUnprocessableEntity, Code: "auto_reply_sender_not_ready", Detail: "auto-reply from_address domain is not enabled for outbound sending"},
	{Err: ErrSenderDomainNotVerified, Status: http.StatusUnprocessableEntity, Code: "auto_reply_sender_not_ready", Detail: "auto-reply from_address domain is not verified"},
	{Err: ErrSenderDKIMNotVerified, Status: http.StatusUnprocessableEntity, Code: "auto_reply_sender_not_ready", Detail: "auto-reply from_address domain is not DKIM verified"},
	{Err: ErrSenderNotReady, Status: http.StatusUnprocessableEntity, Code: "auto_reply_sender_not_ready", Detail: "auto-reply sender is not ready"},
}
