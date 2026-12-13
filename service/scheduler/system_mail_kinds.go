// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/systemmail"
)

// forwardingTokenLifetime is how long a forwarding verification link stays
// valid. It is the default the layout documents, used until the forwarding
// resource that creates these jobs has a place to configure it.
const forwardingTokenLifetime = 24 * time.Hour

// systemMailKinds maps a kind to its renderer. A kind that is not registered
// cannot be sent: the queue records it as a terminal failure rather than leaving
// it to retry forever, because no amount of retrying will add a renderer.
//
// Every kind a producer can enqueue must appear here. A producer and its renderer
// live in different packages and are added by different changes, so registering a
// kind is the step that is easiest to forget and the one that fails silently: the
// notice is queued, then dropped on its first attempt.
// TestSystemMailKindsRegisterEveryKind is the guard.
var systemMailKinds = map[systemmail.Kind]systemMailKind{
	systemmail.KindWorkspaceInvite: {
		actionToken: true,
		tokenExpiry: inviteTokenExpiry,
		render:      renderWorkspaceInvite,
	},
	systemmail.KindForwardingDestinationVerification: {
		actionToken: true,
		tokenExpiry: forwardingTokenExpiry,
		render:      renderForwardingDestinationVerification,
	},
	systemmail.KindForwardingDestinationVerificationFailed: {
		render: renderForwardingDestinationVerificationFailed,
	},
	systemmail.KindInboundStored:              {render: renderInboundStored},
	systemmail.KindWorkspaceWelcome:           renderStoredNotice[systemmail.WorkspaceWelcomeMessage](systemmail.KindWorkspaceWelcome),
	systemmail.KindWorkspaceDeletionRequested: renderStoredNotice[systemmail.WorkspaceDeletionRequestedMessage](systemmail.KindWorkspaceDeletionRequested),
	systemmail.KindWorkspaceDeleted:           renderStoredNotice[systemmail.WorkspaceDeletedMessage](systemmail.KindWorkspaceDeleted),
	systemmail.KindWorkspaceSuspended:         renderStoredNotice[systemmail.WorkspaceSuspendedMessage](systemmail.KindWorkspaceSuspended),
	systemmail.KindWorkspaceSuspensionLifted:  renderStoredNotice[systemmail.WorkspaceSuspensionLiftedMessage](systemmail.KindWorkspaceSuspensionLifted),
	systemmail.KindOutboundPaused:             renderStoredNotice[systemmail.OutboundPausedMessage](systemmail.KindOutboundPaused),
	systemmail.KindOutboundPauseReleased:      renderStoredNotice[systemmail.OutboundPauseReleasedMessage](systemmail.KindOutboundPauseReleased),
	systemmail.KindDomainVerified:             renderStoredNotice[systemmail.DomainVerifiedMessage](systemmail.KindDomainVerified),
	systemmail.KindDomainSuspended:            renderStoredNotice[systemmail.DomainSuspendedMessage](systemmail.KindDomainSuspended),
	systemmail.KindDomainReverified:           renderStoredNotice[systemmail.DomainReverifiedMessage](systemmail.KindDomainReverified),
}

// renderStoredNotice renders a kind whose queued payload is its complete message
// struct. The producer stores the kind's data, so sending decodes it and renders
// the templates as they are now rather than as they were when the job was queued.
// A payload that is not a message struct fails in Catalog.Render, which requires
// the Base envelope every message must carry.
func renderStoredNotice[T any](kind systemmail.Kind) systemMailKind {
	return systemMailKind{
		render: func(s *Service, job db.SystemMailJob, _ string) (systemmail.Message, error) {
			message := new(T)
			if err := json.Unmarshal(job.Payload, message); err != nil {
				return systemmail.Message{}, fmt.Errorf("decode %s payload: %w", kind, err)
			}
			return s.catalog.Render(kind, *message)
		},
	}
}

// renderInboundStored fills the shared envelope from platform settings, so the producer stores only
// the workspace and the hold's start rather than a copy of every link.
func renderInboundStored(s *Service, job db.SystemMailJob, _ string) (systemmail.Message, error) {
	var message systemmail.InboundStoredMessage
	if err := json.Unmarshal(job.Payload, &message); err != nil {
		return systemmail.Message{}, fmt.Errorf("decode %s payload: %w", systemmail.KindInboundStored, err)
	}
	message.Base = systemmail.Base{
		SupportEmail: s.platformMail.SupportAddress,
		DashboardURL: s.platformMail.DashboardBaseURL,
		SiteURL:      s.platformMail.SiteBaseURL,
	}
	return s.catalog.Render(systemmail.KindInboundStored, message)
}

// inviteTokenExpiry reads the invite's own expiry from the queued payload, so a
// link can never outlive the invite it accepts.
func inviteTokenExpiry(job db.SystemMailJob, now time.Time) (time.Time, error) {
	payload, err := decodeInvitePayload(job)
	if err != nil {
		return time.Time{}, err
	}
	if !payload.ExpiresAt.After(now) {
		return time.Time{}, fmt.Errorf("invite %s expired at %s", payload.InviteID, payload.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return payload.ExpiresAt.UTC(), nil
}

func decodeInvitePayload(job db.SystemMailJob) (systemmail.InvitePayload, error) {
	var payload systemmail.InvitePayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return systemmail.InvitePayload{}, fmt.Errorf("decode invite payload: %w", err)
	}
	return payload, nil
}

// forwardingTokenExpiry mints a fresh window on every attempt, because a retry
// cleared the previous token.
func forwardingTokenExpiry(_ db.SystemMailJob, now time.Time) (time.Time, error) {
	return now.Add(forwardingTokenLifetime), nil
}

// renderWorkspaceInvite renders the invitation. The token travels in the URL
// fragment, so it never reaches an HTTP request log, and the page it opens posts
// the token to the accept operation.
func renderWorkspaceInvite(s *Service, job db.SystemMailJob, token string) (systemmail.Message, error) {
	payload, err := decodeInvitePayload(job)
	if err != nil {
		return systemmail.Message{}, err
	}
	inviteURL, err := s.platformMail.inviteURL(token)
	if err != nil {
		return systemmail.Message{}, err
	}
	dashboard := strings.TrimRight(strings.TrimSpace(s.platformMail.DashboardBaseURL), "/")
	return s.catalog.Render(systemmail.KindWorkspaceInvite, systemmail.WorkspaceInviteMessage{
		Base: systemmail.Base{
			SupportEmail: s.platformMail.SupportAddress,
			SiteURL:      s.platformMail.SiteBaseURL,
			DashboardURL: dashboard + "/invites/accept",
			Status:       systemmail.Status{Label: "Invitation", Tone: "neutral"},
			Facts: []systemmail.Fact{
				{Label: "Workspace", Value: payload.WorkspaceSlug},
				{Label: "Role", Value: payload.Role},
			},
			CTA: systemmail.CTA{Label: "Accept the invitation", URL: inviteURL},
		},
		WorkspaceName: payload.WorkspaceSlug,
		Role:          payload.Role,
		InviteURL:     inviteURL,
		ExpiresOn:     noticeDate(payload.ExpiresAt),
	})
}

// renderForwardingDestinationVerification requests confirmation from an address
// outside the customer's workspace, so it names no workspace and no owner.
func renderForwardingDestinationVerification(s *Service, job db.SystemMailJob, token string) (systemmail.Message, error) {
	var payload systemmail.ForwardingVerificationPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return systemmail.Message{}, fmt.Errorf("decode forwarding verification payload: %w", err)
	}
	confirmURL, err := s.platformMail.confirmationURL(token)
	if err != nil {
		return systemmail.Message{}, err
	}
	return s.catalog.Render(systemmail.KindForwardingDestinationVerification, systemmail.ForwardingDestinationVerificationMessage{
		Base: systemmail.Base{
			SupportEmail: s.platformMail.SupportAddress,
			Status:       systemmail.Status{Label: "Confirmation required", Tone: "neutral"},
			CTA:          systemmail.CTA{Label: "Confirm " + payload.EmailAddress, URL: confirmURL},
		},
		EmailAddress:   payload.EmailAddress,
		Reference:      payload.Reference,
		ConfirmURL:     confirmURL,
		ExpiresIn:      expiryLabel(forwardingTokenLifetime),
		ReplyToSupport: s.platformMail.ReplyToAddress,
	})
}

// renderForwardingDestinationVerificationFailed tells an owner that a destination
// stayed unverified. The payload is the small one the sender queues itself, not a
// stored message struct.
func renderForwardingDestinationVerificationFailed(s *Service, job db.SystemMailJob, _ string) (systemmail.Message, error) {
	var payload systemmail.ForwardingVerificationFailedPayload
	if err := json.Unmarshal(job.Payload, &payload); err != nil {
		return systemmail.Message{}, fmt.Errorf("decode forwarding verification failure payload: %w", err)
	}
	dashboardURL := strings.TrimRight(strings.TrimSpace(s.platformMail.DashboardBaseURL), "/") + "/forwarding"
	return s.catalog.Render(systemmail.KindForwardingDestinationVerificationFailed, systemmail.ForwardingDestinationVerificationFailedMessage{
		Base: systemmail.Base{
			SupportEmail: s.platformMail.SupportAddress,
			SiteURL:      s.platformMail.SiteBaseURL,
			DashboardURL: dashboardURL,
			Status:       systemmail.Status{Label: "Verification failed", Tone: "warning"},
			Note: systemmail.Callout{
				Title: "What this means",
				Body:  "The address stays unverified, so a rule that forwards to it will not deliver. Nothing breaks while you fix it, because nothing is delivered to an unconfirmed address.",
			},
			Facts: []systemmail.Fact{
				{Label: "Destination", Value: payload.EmailAddress},
				{Label: "Reference", Value: payload.Reference},
				{Label: "Attempts", Value: payload.Attempts},
			},
			CTA: systemmail.CTA{Label: "Open destinations", URL: dashboardURL},
		},
		EmailAddress: payload.EmailAddress,
		Reference:    payload.Reference,
		Attempts:     payload.Attempts,
	})
}

// inviteURL builds the dashboard link an invite opens. The token travels in the
// URL fragment, so it never reaches an HTTP request log.
func (p PlatformMailSettings) inviteURL(token string) (string, error) {
	base := strings.TrimRight(strings.TrimSpace(p.DashboardBaseURL), "/")
	if base == "" {
		return "", errors.New("system mail dashboard base URL is not configured")
	}
	parsed, err := url.Parse(base + "/invites/accept")
	if err != nil {
		return "", fmt.Errorf("parse system mail dashboard base URL: %w", err)
	}
	if parsed.Host == "" {
		return "", errors.New("system mail dashboard base URL is not configured")
	}
	parsed.Fragment = url.Values{"token": []string{token}}.Encode()
	return parsed.String(), nil
}

// confirmationURL builds the forwarding confirmation link, also with the token
// in the fragment.
func (p PlatformMailSettings) confirmationURL(token string) (string, error) {
	base := strings.TrimSpace(p.ConfirmationBaseURL)
	if base == "" {
		return "", errors.New("system mail confirmation base URL is not configured")
	}
	parsed, err := url.Parse(base)
	if err != nil {
		return "", fmt.Errorf("parse system mail confirmation base URL: %w", err)
	}
	parsed.Fragment = url.Values{"token": []string{token}}.Encode()
	return parsed.String(), nil
}

// expiryLabel describes a token lifetime in the wording a recipient reads.
func expiryLabel(ttl time.Duration) string {
	if ttl <= 0 {
		return "24 hours"
	}
	if ttl%time.Hour == 0 {
		hours := int(ttl / time.Hour)
		if hours == 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", hours)
	}
	return ttl.String()
}
