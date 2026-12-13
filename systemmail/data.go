// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package systemmail renders and submits the transactional email Corbie sends
// to its own customers about their account and their mail service.
//
// These messages are service notices, not marketing: they are sent because
// Corbie changed something the recipient depends on, or because something the
// recipient owns needs attention. A template therefore never carries an
// unsubscribe link or any other opt-out for the notice itself.
//
// Every kind lives in its own directory under templates as a pair of files:
//
//	templates/<kind>/body.html
//	templates/<kind>/body.txt
//
// The HTML body defines three named templates. "subject" and "preheader" are
// rendered as plain text for the SMTP headers so a value can never introduce a
// header; "content" is rendered inside the shared layout in templates/layout.html.
// The text body is a self-contained fallback with no HTML in it.
//
// A Catalog renders the kinds registered with it. NewCatalog registers the kinds
// core owns; a module that owns more templates registers them with its own
// fs.FS, so its kinds render inside the same layout (core/ARCHITECTURE.md,
// extension point 6).
package systemmail

import (
	"reflect"
	"time"

	"uuid"
)

// Kind names one transactional email kind. The value is also the template
// directory name, so a kind without templates fails to register.
type Kind string

// Base carries the fields every platform mail renders: the links a recipient
// needs to act and the shared blocks repeated across kinds.
//
// There is no recipient name. A self-service account owner's name is not
// persisted here, and a forwarding destination owner has no name on record at
// all, so every kind greets the reader generically instead of depending on a
// value that cannot be sourced.
//
// A message struct embeds Base, so building one means filling the envelope once
// and adding only the values its own prose interpolates.
type Base struct {
	// SupportEmail is the address a recipient can reply to. It is required.
	SupportEmail string `json:"support_email"`
	// DashboardURL is the absolute https address of the page where the recipient
	// acts on this message. It is required for every kind except the ones sent to
	// an address outside the customer's workspace.
	DashboardURL string `json:"dashboard_url"`
	// SiteURL is the absolute https base of the public site, which serves the
	// customer documentation under /docs/. It is required for the same kinds as
	// DashboardURL so a documentation link cannot point at a dead host, and it is
	// the only thing a template may prefix a documentation path with.
	SiteURL string `json:"site_url"`
	// Status is the optional chip above the heading. It carries wording, so tone
	// is never the only signal.
	Status Status `json:"status"`
	// Facts is the optional label/value summary rendered under the prose.
	Facts []Fact `json:"facts"`
	// CTA is the optional primary action.
	CTA CTA `json:"cta"`
	// Note is the optional highlighted explanation, used for a reason, a cause,
	// or the evidence behind a decision.
	Note Callout `json:"note"`
}

// Envelope returns the shared envelope fields. Message structs embed Base, so
// every one of them satisfies the interface Catalog.Render uses to validate an
// envelope.
func (b Base) Envelope() Base { return b }

// Status is the chip above the heading. Label is the wording shown to the
// recipient; Tone only chooses a colour and never carries meaning alone.
type Status struct {
	Label string `json:"label"`
	// Tone is one of "critical", "warning", "positive", or "neutral". An empty
	// tone renders as neutral.
	Tone string `json:"tone"`
}

// Fact is one row of the summary table under the prose.
type Fact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

// CTA is the primary action. Label is the visible link text and must describe
// the destination on its own, because a screen reader may read it out of context.
type CTA struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Callout is a highlighted explanation block. Body is required to render;
// Title is an optional short kicker above it.
type Callout struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// WorkspaceWelcomeMessage announces a workspace that finished setup. It names
// the workspace only: Corbie has no account layer above a workspace, and the
// recipient is its first owner.
type WorkspaceWelcomeMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
}

// WorkspaceDeletionRequestedMessage confirms that a workspace deletion was
// accepted.
//
// RequestTenantDeletion is immediate and irreversible: it moves
// tenant_identity_states to 'deleting' and has no scheduled date, no grace
// period, and no cancel operation, so this kind must not promise any of the
// three until that changes.
type WorkspaceDeletionRequestedMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
}

// WorkspaceDeletedMessage reports a completed workspace deletion.
//
// Closing a workspace removes its tenants row once its resources are gone, so
// the caller records DeletedOn at that point; nothing sends this kind until
// workspace closure is ported.
type WorkspaceDeletedMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	DeletedOn     string `json:"deleted_on"`
}

// InboundStoredMessage tells a workspace's owners that inbound mail is being kept rather than
// forwarded while an outbound hold stops its sending. The scheduler fills Base at send time, so a
// producer stores only the workspace and when the hold began.
type InboundStoredMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	HeldSince     string `json:"held_since"`
}

// WorkspaceSuspendedMessage reports an operator suspension and the reason given
// for it.
//
// A suspension is an access hold (tenant_holds): SuspendedOn is the hold's set_at
// and Reason its reason. The hold's set_by holds the acting principal
// identifier, so any "suspended by" fact must be a static label the caller
// chooses rather than that value.
type WorkspaceSuspendedMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	Reason        string `json:"reason"`
	SuspendedOn   string `json:"suspended_on"`
}

// WorkspaceSuspensionLiftedMessage reports that an operator suspension ended.
type WorkspaceSuspensionLiftedMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
}

// OutboundPausedMessage reports an automatic abuse-control pause. It is the
// highest-priority message in this package: the recipient's mail is being
// refused, and nothing else tells them.
type OutboundPausedMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	PausedOn      string `json:"paused_on"`
	// Cause is the customer-facing name of the finding that triggered the pause.
	Cause string `json:"cause"`
	// Evidence is the one-sentence measurement behind the pause, in customer
	// terms. It must not carry internal identifiers, thresholds, or scores that
	// the tenant API does not already disclose.
	Evidence string `json:"evidence"`
}

// OutboundPauseReleasedMessage reports that an operator released the pause.
type OutboundPauseReleasedMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	ReleasedOn    string `json:"released_on"`
}

// DomainVerifiedMessage reports that a domain passed every DNS check.
type DomainVerifiedMessage struct {
	Base
	DomainName string `json:"domain_name"`
}

// DomainSuspendedMessage reports that a verified domain regressed and is no
// longer accepted for sending.
type DomainSuspendedMessage struct {
	Base
	DomainName  string `json:"domain_name"`
	FailedCheck string `json:"failed_check"`
	CheckedOn   string `json:"checked_on"`
}

// DomainReverifiedMessage reports that a suspended domain passed every check
// again.
type DomainReverifiedMessage struct {
	Base
	DomainName string `json:"domain_name"`
}

// ForwardingDestinationVerificationMessage asks the owner of an address to
// confirm it as a forwarding destination.
//
// This is the only message sent to someone outside the customer's workspace, so
// it must not name the workspace, the tenant, or the person who configured the
// destination: the address owner may have no relationship with that customer.
type ForwardingDestinationVerificationMessage struct {
	Base
	EmailAddress string `json:"email_address"`
	Reference    string `json:"reference"`
	ConfirmURL   string `json:"confirm_url"`
	ExpiresIn    string `json:"expires_in"`
	// ReplyToSupport is the support address, repeated in the body so the
	// recipient can report a destination they did not expect.
	ReplyToSupport string `json:"reply_to_support"`
}

// ForwardingDestinationVerificationFailedMessage tells a workspace owner that a
// destination could not be verified, so rules using it will not deliver.
type ForwardingDestinationVerificationFailedMessage struct {
	Base
	EmailAddress string `json:"email_address"`
	Reference    string `json:"reference"`
	Attempts     string `json:"attempts"`
}

// WorkspaceInviteMessage invites one address to join a workspace with a role.
//
// The link is the only way in: the token is minted when the sender sends the
// message, kept only as a hash on the mail job, and consumed by the acceptance,
// so the message must carry no other copy of it. The recipient may have no
// account yet, which is why the template tells them to sign in when the
// dashboard asks rather than assuming a session.
type WorkspaceInviteMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	Role          string `json:"role"`
	InviteURL     string `json:"invite_url"`
	ExpiresOn     string `json:"expires_on"`
}

// InvitePayload is the data an invite's mail job stores until the sender
// renders it. It carries no token: the sender mints one at send time, and the
// payload stays valid across retries only while the invite's own expiry holds.
type InvitePayload struct {
	InviteID      uuid.UUID `json:"invite_id"`
	WorkspaceSlug string    `json:"workspace_slug"`
	Role          string    `json:"role"`
	ExpiresAt     time.Time `json:"expires_at"`
}

// ForwardingVerificationPayload is the data a forwarding destination's
// verification job stores until the sender renders it. The token is minted at
// send time and never stored in the payload.
type ForwardingVerificationPayload struct {
	EmailAddress string `json:"email_address"`
	Reference    string `json:"reference"`
}

// ForwardingVerificationFailedPayload is the data the sender queues for a
// workspace owner when a destination could not be confirmed.
type ForwardingVerificationFailedPayload struct {
	EmailAddress string `json:"email_address"`
	Reference    string `json:"reference"`
	Attempts     string `json:"attempts"`
}

// coreKinds ties each kind core owns to the message struct its templates read
// and to its envelope rules. Catalog.Register documents why the type is part of
// the registration; WithoutDashboard is the rule for the kinds whose recipient
// has no dashboard to act in (Base).
func coreKinds() map[Kind]Registration {
	return map[Kind]Registration{
		KindWorkspaceWelcome:                        {Message: reflect.TypeFor[WorkspaceWelcomeMessage]()},
		KindWorkspaceDeletionRequested:              {Message: reflect.TypeFor[WorkspaceDeletionRequestedMessage](), WithoutDashboard: true},
		KindWorkspaceDeleted:                        {Message: reflect.TypeFor[WorkspaceDeletedMessage](), WithoutDashboard: true},
		KindInboundStored:                           {Message: reflect.TypeFor[InboundStoredMessage]()},
		KindWorkspaceSuspended:                      {Message: reflect.TypeFor[WorkspaceSuspendedMessage]()},
		KindWorkspaceSuspensionLifted:               {Message: reflect.TypeFor[WorkspaceSuspensionLiftedMessage]()},
		KindOutboundPaused:                          {Message: reflect.TypeFor[OutboundPausedMessage]()},
		KindOutboundPauseReleased:                   {Message: reflect.TypeFor[OutboundPauseReleasedMessage]()},
		KindDomainVerified:                          {Message: reflect.TypeFor[DomainVerifiedMessage]()},
		KindDomainSuspended:                         {Message: reflect.TypeFor[DomainSuspendedMessage]()},
		KindDomainReverified:                        {Message: reflect.TypeFor[DomainReverifiedMessage]()},
		KindForwardingDestinationVerification:       {Message: reflect.TypeFor[ForwardingDestinationVerificationMessage](), WithoutDashboard: true},
		KindForwardingDestinationVerificationFailed: {Message: reflect.TypeFor[ForwardingDestinationVerificationFailedMessage]()},
		KindWorkspaceInvite:                         {Message: reflect.TypeFor[WorkspaceInviteMessage]()},
	}
}
