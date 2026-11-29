package systemmail

import (
	"embed"
	"fmt"
	"net/mail"
	"net/url"
	"reflect"
	"strings"
	texttemplate "text/template"
)

// The whole template tree is embedded so a deployment carries the exact
// templates it was built with, and so a missing kind fails at startup or in a
// test rather than at send time.
//
//go:embed templates
var templatesFS embed.FS

// Template names and paths used by the renderer.
const (
	templatesDir      = "templates"
	layoutFile        = "layout.html"
	htmlBodyFile      = "body.html"
	textBodyFile      = "body.txt"
	layoutTemplate    = "layout"
	contentTemplate   = "content"
	subjectTemplate   = "subject"
	preheaderTemplate = "preheader"
	maxSubjectLength  = 200
)

// KindWorkspaceWelcome announces a workspace that finished setup.
const KindWorkspaceWelcome Kind = "workspace_welcome"

// KindWorkspaceProvisioningFailed reports a workspace whose setup did not finish.
const KindWorkspaceProvisioningFailed Kind = "workspace_provisioning_failed"

// KindWorkspaceDeletionRequested confirms a queued workspace deletion.
const KindWorkspaceDeletionRequested Kind = "workspace_deletion_requested"

// KindWorkspaceDeleted reports a completed workspace deletion.
const KindWorkspaceDeleted Kind = "workspace_deleted"

// KindWorkspaceSuspended reports an operator suspension of a workspace.
const KindWorkspaceSuspended Kind = "workspace_suspended"

// KindWorkspaceSuspensionLifted reports that an operator suspension ended.
const KindWorkspaceSuspensionLifted Kind = "workspace_suspension_lifted"

// KindAccountClosed confirms that a customer account was closed.
const KindAccountClosed Kind = "account_closed"

// KindBillingSuspended reports that billing suspended the account's workspaces.
const KindBillingSuspended Kind = "billing_suspended"

// KindBillingRestored reports that billing recovered and the workspace is active.
const KindBillingRestored Kind = "billing_restored"

// KindTrialEnding warns that a trial converts to a paid subscription.
const KindTrialEnding Kind = "trial_ending"

// KindPlanChangeApplied reports a deferred plan change that Paddle confirmed.
const KindPlanChangeApplied Kind = "plan_change_applied"

// KindPlanChangeFailed reports a plan change that Paddle rejected.
const KindPlanChangeFailed Kind = "plan_change_failed"

// KindAllowanceThreshold reports metered usage against a period allowance.
const KindAllowanceThreshold Kind = "allowance_threshold"

// KindUsageAllowancePaused reports that a directly settled subscription reached
// its hard task allowance and its workspaces paused.
const KindUsageAllowancePaused Kind = "usage_allowance_paused"

// KindUsageAllowanceRestored reports that a paused direct subscription resumed
// with a new billing period.
const KindUsageAllowanceRestored Kind = "usage_allowance_restored"

// KindOutboundPaused reports an automatic abuse-control pause.
const KindOutboundPaused Kind = "outbound_paused"

// KindOutboundPauseReleased reports that an operator released the pause.
const KindOutboundPauseReleased Kind = "outbound_pause_released"

// KindAbuseFindingDigest reports high or critical findings that have not paused
// sending yet.
const KindAbuseFindingDigest Kind = "abuse_finding_digest"

// KindDomainVerified reports that a domain passed every DNS check.
const KindDomainVerified Kind = "domain_verified"

// KindDomainSuspended reports that a verified domain regressed.
const KindDomainSuspended Kind = "domain_suspended"

// KindDomainReverified reports that a suspended domain passed every check again.
const KindDomainReverified Kind = "domain_reverified"

// KindForwardingDestinationVerification asks an address owner to confirm a
// forwarding destination.
const KindForwardingDestinationVerification Kind = "forwarding_destination_verification"

// KindForwardingDestinationVerificationFailed reports a destination that could
// not be verified.
const KindForwardingDestinationVerificationFailed Kind = "forwarding_destination_verification_failed"

// Message is one rendered email, ready for the sender.
type Message struct {
	// Subject is the SMTP Subject value. It never contains a line break.
	Subject string
	// Preheader is the hidden preview line the client shows beside the subject.
	Preheader string
	// HTML is the complete multipart/alternative HTML body.
	HTML string
	// Text is the complete multipart/alternative plain-text body.
	Text string
}

// renderHTML executes the kind's parsed body inside the catalog's layout.
func (t *kindTemplates) renderHTML(data any) (string, error) {
	var out strings.Builder
	if err := t.html.ExecuteTemplate(&out, layoutTemplate, data); err != nil {
		return "", fmt.Errorf("render %s html body: %w", t.kind, err)
	}
	return out.String(), nil
}

// renderHeaders renders the subject and preheader through a text template, not
// an HTML one, so a value containing "&" or "<" is not escaped into the header.
func (t *kindTemplates) renderHeaders(data any) (subject string, preheader string, err error) {
	subject, err = executeText(t.header, subjectTemplate, data)
	if err != nil {
		return "", "", fmt.Errorf("render %s subject: %w", t.kind, err)
	}
	subject, err = cleanSubject(subject)
	if err != nil {
		return "", "", fmt.Errorf("%s subject: %w", t.kind, err)
	}
	preheader, err = executeText(t.header, preheaderTemplate, data)
	if err != nil {
		return "", "", fmt.Errorf("render %s preheader: %w", t.kind, err)
	}
	return subject, preheader, nil
}

func (t *kindTemplates) renderText(data any) (string, error) {
	body, err := executeText(t.text, textBodyFile, data)
	if err != nil {
		return "", fmt.Errorf("render %s text body: %w", t.kind, err)
	}
	return wrapText(body), nil
}

// textWrapWidth is the column the plain-text body wraps at. Mail clients do not
// reflow text/plain, so a long value a caller supplies, such as an evidence
// sentence or a reason, would otherwise produce a line the reader has to scroll.
// It is wider than the templates wrap their own prose, so the wrapper only ever
// fires on a substituted value and never re-flows copy that is already laid out.
const textWrapWidth = 80

// wrapText soft-wraps every line of a rendered plain-text body at textWrapWidth.
// A line whose first word already reaches the width is left intact, which keeps
// URLs and opaque references from being split.
func wrapText(body string) string {
	lines := strings.Split(body, "\n")
	wrapped := make([]string, 0, len(lines))
	for _, line := range lines {
		wrapped = append(wrapped, wrapLine(line)...)
	}
	return strings.Join(wrapped, "\n")
}

// wrapLine wraps one line, keeping its leading indentation and giving a list
// item a hanging indent so a wrapped item still reads as one item.
func wrapLine(line string) []string {
	if len(line) <= textWrapWidth {
		return []string{line}
	}
	prefix := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
	words := strings.Fields(line)
	if len(words) < 2 || len(prefix)+len(words[0])+1 >= textWrapWidth {
		return []string{line}
	}
	continuation := prefix + hangIndent(words[0])
	var out []string
	current := prefix + words[0]
	for _, word := range words[1:] {
		if len(current)+1+len(word) <= textWrapWidth {
			current += " " + word
			continue
		}
		out = append(out, current)
		current = continuation + word
	}
	return append(out, current)
}

// hangIndent returns the indentation a wrapped list item continues with, so the
// second line of "3. Some long sentence" lines up under the text rather than
// under the marker.
func hangIndent(marker string) string {
	if marker == "-" || marker == "*" {
		return "  "
	}
	digits := strings.TrimSuffix(marker, ".")
	if digits != marker && digits != "" && strings.Trim(digits, "0123456789") == "" {
		return strings.Repeat(" ", len(marker)+1)
	}
	return ""
}

func executeText(set *texttemplate.Template, name string, data any) (string, error) {
	if set.Lookup(name) == nil {
		return "", fmt.Errorf("template %q is not defined", name)
	}
	var out strings.Builder
	if err := set.ExecuteTemplate(&out, name, data); err != nil {
		return "", err
	}
	return out.String(), nil
}

// cleanSubject rejects a rendered subject that could split the SMTP header.
// Every value that reaches a subject is producer-controlled, so this is the
// boundary that keeps a display name or a domain from injecting a header.
func cleanSubject(subject string) (string, error) {
	if strings.ContainsAny(subject, "\r\n") {
		return "", fmt.Errorf("subject must not contain a line break")
	}
	subject = strings.TrimSpace(subject)
	if subject == "" {
		return "", fmt.Errorf("subject must not be empty")
	}
	if len(subject) > maxSubjectLength {
		return "", fmt.Errorf("subject exceeds %d bytes", maxSubjectLength)
	}
	return subject, nil
}

type enveloper interface {
	Envelope() Base
}

// validateEnvelope rejects data that cannot become a message the recipient can
// act on: no support address to reply to, or a link the kind needs that is
// missing or not https.
func (t *kindTemplates) validateEnvelope(data any) error {
	carrier, ok := data.(enveloper)
	if !ok {
		return fmt.Errorf("data for %s does not carry a systemmail.Base envelope", t.kind)
	}
	envelope := carrier.Envelope()
	if _, err := mail.ParseAddress(envelope.SupportEmail); err != nil {
		return fmt.Errorf("%s support email %q: %w", t.kind, envelope.SupportEmail, err)
	}
	if t.data.WithoutDashboard {
		return nil
	}
	if err := requireHTTPSURL(envelope.DashboardURL); err != nil {
		return fmt.Errorf("%s dashboard link: %w", t.kind, err)
	}
	if err := requireHTTPSURL(envelope.SiteURL); err != nil {
		return fmt.Errorf("%s site link: %w", t.kind, err)
	}
	return nil
}

// validateMessageType rejects a message struct that belongs to another kind. The
// type decides which fields the templates interpolate, so the wrong one renders
// every value empty without failing.
func (t *kindTemplates) validateMessageType(data any) error {
	got := reflect.TypeOf(data)
	if got != nil && got.Kind() == reflect.Pointer {
		got = got.Elem()
	}
	if got != t.data.Message {
		return fmt.Errorf("data for %s is %v, not %v", t.kind, got, t.data.Message)
	}
	return nil
}

func requireHTTPSURL(raw string) error {
	if strings.TrimSpace(raw) == "" {
		return fmt.Errorf("is required")
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%q is not a URL: %w", raw, err)
	}
	if parsed.Scheme != "https" || parsed.Host == "" {
		return fmt.Errorf("%q must be an absolute https URL", raw)
	}
	return nil
}

// kindFile is the path of one template file inside a registered fs.FS, which is
// rooted at a templates directory.
func kindFile(kind Kind, name string) string {
	return string(kind) + "/" + name
}
