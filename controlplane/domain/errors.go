package domain

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The domain resource's domain errors.
var (
	// ErrNotFound is a domain the workspace does not have.
	ErrNotFound = errors.New("domain: not found")
	// ErrAlreadyClaimed is a domain name this or another workspace has already onboarded for sending.
	ErrAlreadyClaimed = errors.New("domain: already claimed")
	// ErrSendingNotEnabled is a sending change to a domain onboarded only for inbound mail.
	ErrSendingNotEnabled = errors.New("domain: not enabled for outbound sending")
	// ErrListenerNotFound is a listener the workspace does not have.
	ErrListenerNotFound = errors.New("domain: listener not found")
	// ErrNotSubmissionListener is a sending-domain policy on a listener that is not for submission.
	ErrNotSubmissionListener = errors.New("sending-domain-policy is only valid for submission listeners")
	// ErrQuotaExceeded is a workspace that has reached its domain limit.
	ErrQuotaExceeded = errors.New("domain: domain quota exceeded")
)

// Errors is the resource's table in the one error mapping. The codes are mxRaven's.
var Errors = []api.Mapping{
	{Err: ErrNotFound, Status: http.StatusNotFound, Code: "domain_not_found", Detail: "domain not found"},
	{Err: ErrAlreadyClaimed, Status: http.StatusConflict, Code: "domain_already_claimed", Detail: "domain is already claimed"},
	{Err: ErrSendingNotEnabled, Status: http.StatusConflict, Code: "sending_not_enabled", Detail: "domain is not enabled for outbound sending"},
	{Err: ErrListenerNotFound, Status: http.StatusNotFound, Code: "listener_not_found", Detail: "listener not found"},
	{Err: ErrNotSubmissionListener, Status: http.StatusUnprocessableEntity, Code: "listener_type_invalid", Detail: ErrNotSubmissionListener.Error()},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "domain_quota_exceeded", Detail: "the workspace domain quota has been reached"},
}
