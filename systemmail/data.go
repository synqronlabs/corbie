// Package systemmail renders the transactional email Corbie sends to its own
// customers about their account and their mail service.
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

import "reflect"

// Kind names one transactional email kind. The value is also the template
// directory name, so a kind without templates fails to register.
type Kind string

// Base carries the fields every platform mail renders: the links a recipient
// needs to act and the shared blocks repeated across kinds.
//
// There is no recipient name. A self-service account owner's name is held only
// by ZITADEL and never persisted here, and a forwarding destination owner has no
// name on record at all, so every kind greets the reader generically instead of
// depending on a value that cannot be sourced.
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
// every one of them satisfies the interface Render uses to validate an envelope.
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

// Finding is one signal in the deliverability digest.
type Finding struct {
	// Label names the signal in customer language, for example "Hard bounce rate".
	Label string `json:"label"`
	// Severity is one of "critical", "high", "medium", "low", or "info".
	Severity string `json:"severity"`
	// Detail is one sentence of measured evidence.
	Detail string `json:"detail"`
}

// WorkspaceWelcomeMessage announces a workspace that finished setup.
type WorkspaceWelcomeMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	AccountName   string `json:"account_name"`
}

// WorkspaceProvisioningFailedMessage reports a workspace whose setup did not
// finish, after Corbie stopped retrying on its own.
//
// The terminal condition is a tenant_zitadel_provision workflow job with
// attempt_count at max_attempts, which ListRunnableWorkflowJobs stops claiming.
// Nothing publishes that fact, so the scheduler has to detect it before this
// kind can be sent. FailedStep must be a static label the caller chooses:
// workflow_jobs.last_error holds a raw Go error from the identity client and
// must never reach a recipient.
type WorkspaceProvisioningFailedMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	FailedStep    string `json:"failed_step"`
	Attempts      string `json:"attempts"`
}

// WorkspaceDeletionRequestedMessage confirms that a workspace deletion was
// accepted.
//
// Only a tenant with no customer_workspaces row may be deleted through the
// platform API; a customer workspace is removed through the customer-account
// lifecycle instead. RequestTenantDeletion is immediate and irreversible: it
// moves tenant_identity_states to 'deleting' and has no scheduled date, no grace
// period, and no cancel operation, so this kind must not promise any of the
// three until that changes.
type WorkspaceDeletionRequestedMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
}

// WorkspaceDeletedMessage reports a completed workspace deletion.
//
// Nothing calls MarkCustomerWorkspaceDeleted yet, so this kind is unreachable
// until workspace deletion ships. Read DeletedOn from that query's
// customer_workspaces.deleted_at: it is the only real deletion timestamp,
// because tenants carries no deleted_at and the tenant row is never removed.
type WorkspaceDeletedMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	DeletedOn     string `json:"deleted_on"`
}

// WorkspaceSuspendedMessage reports an operator suspension and the reason given
// for it.
//
// SuspendedOn is tenants.suspended_at and Reason is tenants.suspension_reason,
// which SetTenantSuspension requires when suspending. tenants.suspended_by holds
// the acting principal identifier, so any "suspended by" fact must be a static
// label the caller chooses rather than that value.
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

// AccountClosedMessage confirms that a customer account was closed.
//
// Nothing sets customer_accounts.status to 'closed' yet, so this kind is
// unreachable until account closure ships. That change owes the message a
// closed_at column: the row carries only created_at and updated_at, and
// updated_at would report the wrong instant.
type AccountClosedMessage struct {
	Base
	AccountName string `json:"account_name"`
	ClosedOn    string `json:"closed_on"`
}

// BillingSuspendedMessage reports that a subscription left a state that grants
// service, which suspended the account's workspaces.
type BillingSuspendedMessage struct {
	Base
	WorkspaceName      string `json:"workspace_name"`
	SubscriptionStatus string `json:"subscription_status"`
	PortalURL          string `json:"portal_url"`
}

// BillingRestoredMessage reports that billing recovered and the workspace is
// active again.
type BillingRestoredMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
}

// TrialEndingMessage warns that a trial converts to a paid subscription.
//
// TrialEndsOn is customer_subscriptions.current_period_end while the status is
// trialing. Amount is billing_plans.base_fee_minor_units formatted in the plan
// currency: it is the plan fee, excluding tax and metered usage, which Paddle
// adds to the charge it collects. The template says so, and the wording must
// keep saying so.
type TrialEndingMessage struct {
	Base
	PlanName    string `json:"plan_name"`
	Amount      string `json:"amount"`
	TrialEndsOn string `json:"trial_ends_on"`
}

// PlanChangeAppliedMessage reports a plan change Corbie deferred and has now
// confirmed with Paddle.
type PlanChangeAppliedMessage struct {
	Base
	PlanName    string `json:"plan_name"`
	EffectiveOn string `json:"effective_on"`
}

// PlanChangeFailedMessage reports a plan change that Paddle rejected, which left
// the subscription on its previous plan.
//
// Reason must be customer-safe wording the caller maps from
// provider_error on the operation: that column holds the raw provider or
// transport error and must not be rendered.
type PlanChangeFailedMessage struct {
	Base
	PlanName string `json:"plan_name"`
	Reason   string `json:"reason"`
}

// AllowanceThresholdMessage reports metered usage against a period allowance.
//
// Values come from usage_period_estimates, which the billing worker maintains
// for the open period: quantity, included_units, unit_price_minor_units and
// period_end. MetricLabel has no source in the database or in Go: the labels
// live only in packages/catalog/catalog.json and the seed SQL, so a caller must
// supply one from a fixed mapping rather than echoing the raw metric_key.
type AllowanceThresholdMessage struct {
	Base
	WorkspaceName string `json:"workspace_name"`
	MetricLabel   string `json:"metric_label"`
	Percent       string `json:"percent"`
	Used          string `json:"used"`
	Allowance     string `json:"allowance"`
	OverageRate   string `json:"overage_rate"`
	PeriodEndsOn  string `json:"period_ends_on"`
	// Overage is true once usage is billable beyond the included allowance.
	Overage bool `json:"overage"`
	// Blocked is true when the subscription pauses instead of charging overage.
	Blocked bool `json:"blocked"`
}

// UsageAllowancePausedMessage reports that a directly settled plan reached its
// hard task allowance and paused the account's workspaces.
type UsageAllowancePausedMessage struct {
	Base
	PlanName     string `json:"plan_name"`
	Metrics      string `json:"metrics"`
	PeriodEndsOn string `json:"period_ends_on"`
}

// UsageAllowanceRestoredMessage reports that a new period restored service.
type UsageAllowanceRestoredMessage struct {
	Base
	PlanName string `json:"plan_name"`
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

// AbuseFindingDigestMessage reports high or critical findings that have not
// caused a pause yet, at most once a day.
type AbuseFindingDigestMessage struct {
	Base
	WorkspaceName string    `json:"workspace_name"`
	Findings      []Finding `json:"findings"`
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

// coreKinds ties each kind core owns to the message struct its templates read
// and to its envelope rules. Catalog.Register documents why the type is part of
// the registration; WithoutDashboard is the rule for the kinds whose recipient
// has no dashboard to act in (Base).
func coreKinds() map[Kind]Registration {
	return map[Kind]Registration{
		KindWorkspaceWelcome:                        {Message: reflect.TypeFor[WorkspaceWelcomeMessage]()},
		KindWorkspaceProvisioningFailed:             {Message: reflect.TypeFor[WorkspaceProvisioningFailedMessage]()},
		KindWorkspaceDeletionRequested:              {Message: reflect.TypeFor[WorkspaceDeletionRequestedMessage](), WithoutDashboard: true},
		KindWorkspaceDeleted:                        {Message: reflect.TypeFor[WorkspaceDeletedMessage](), WithoutDashboard: true},
		KindWorkspaceSuspended:                      {Message: reflect.TypeFor[WorkspaceSuspendedMessage]()},
		KindWorkspaceSuspensionLifted:               {Message: reflect.TypeFor[WorkspaceSuspensionLiftedMessage]()},
		KindAccountClosed:                           {Message: reflect.TypeFor[AccountClosedMessage](), WithoutDashboard: true},
		KindBillingSuspended:                        {Message: reflect.TypeFor[BillingSuspendedMessage]()},
		KindBillingRestored:                         {Message: reflect.TypeFor[BillingRestoredMessage]()},
		KindTrialEnding:                             {Message: reflect.TypeFor[TrialEndingMessage]()},
		KindPlanChangeApplied:                       {Message: reflect.TypeFor[PlanChangeAppliedMessage]()},
		KindPlanChangeFailed:                        {Message: reflect.TypeFor[PlanChangeFailedMessage]()},
		KindAllowanceThreshold:                      {Message: reflect.TypeFor[AllowanceThresholdMessage]()},
		KindUsageAllowancePaused:                    {Message: reflect.TypeFor[UsageAllowancePausedMessage]()},
		KindUsageAllowanceRestored:                  {Message: reflect.TypeFor[UsageAllowanceRestoredMessage]()},
		KindOutboundPaused:                          {Message: reflect.TypeFor[OutboundPausedMessage]()},
		KindOutboundPauseReleased:                   {Message: reflect.TypeFor[OutboundPauseReleasedMessage]()},
		KindAbuseFindingDigest:                      {Message: reflect.TypeFor[AbuseFindingDigestMessage]()},
		KindDomainVerified:                          {Message: reflect.TypeFor[DomainVerifiedMessage]()},
		KindDomainSuspended:                         {Message: reflect.TypeFor[DomainSuspendedMessage]()},
		KindDomainReverified:                        {Message: reflect.TypeFor[DomainReverifiedMessage]()},
		KindForwardingDestinationVerification:       {Message: reflect.TypeFor[ForwardingDestinationVerificationMessage](), WithoutDashboard: true},
		KindForwardingDestinationVerificationFailed: {Message: reflect.TypeFor[ForwardingDestinationVerificationFailedMessage]()},
	}
}
