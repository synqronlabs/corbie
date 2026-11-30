package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	db "corbie.sh/store/postgres/gen"
	platformmail "corbie.sh/systemmail"
)

// PlatformMailSettings carries the platform mail addresses a notice needs.
//
// It mirrors the control-plane platform mail section because every producer shares
// one submission identity. The scheduler only needs the addresses and links, not
// the transport, which stays with the control plane.
type PlatformMailSettings struct {
	Enabled          bool
	SupportAddress   string
	SiteBaseURL      string
	DashboardBaseURL string
}

// enqueueDomainStatusNotice queues the notice for a domain whose verification
// status just changed. A scan that finds no change queues nothing, because the
// caller only reaches here on a transition.
func enqueueDomainStatusNotice(ctx context.Context, q db.Querier, settings PlatformMailSettings, domain db.Domain, priorStatus, newStatus string, result dnsVerificationResult, checkedAt time.Time) error {
	if !settings.Enabled {
		return nil
	}
	kind, ok := domainStatusNoticeKind(priorStatus, newStatus)
	if !ok {
		return nil
	}
	recipient, err := domainNoticeRecipient(ctx, q, domain.TenantID)
	if err != nil {
		return err
	}
	if recipient == "" {
		return nil
	}
	dashboardURL := strings.TrimRight(settings.DashboardBaseURL, "/") + "/domains"
	base := platformmail.Base{
		SupportEmail: settings.SupportAddress,
		SiteURL:      settings.SiteBaseURL,
		DashboardURL: dashboardURL,
	}
	facts := []platformmail.Fact{
		{Label: "Domain", Value: domain.DomainName},
		{Label: "Checked on", Value: platformmail.FormatDate(checkedAt)},
	}
	withChecks := func() []platformmail.Fact {
		return append(append([]platformmail.Fact{}, facts...),
			platformmail.Fact{Label: "SPF", Value: verificationWord(result.SPFVerified)},
			platformmail.Fact{Label: "DKIM", Value: dkimWord(result.DKIMMXR1Verified, result.DKIMMXR2Verified)},
			platformmail.Fact{Label: "DMARC", Value: verificationWord(result.DMARCVerified)},
		)
	}
	var data any
	switch kind {
	case platformmail.KindDomainVerified:
		base.Status = platformmail.Status{Label: "Domain verified", Tone: "positive"}
		base.CTA = platformmail.CTA{Label: "Open domains", URL: dashboardURL}
		base.Facts = withChecks()
		data = platformmail.DomainVerifiedMessage{Base: base, DomainName: domain.DomainName}
	case platformmail.KindDomainReverified:
		base.Status = platformmail.Status{Label: "Domain restored", Tone: "positive"}
		base.CTA = platformmail.CTA{Label: "Open domains", URL: dashboardURL}
		base.Facts = append(append([]platformmail.Fact{}, facts...), platformmail.Fact{Label: "SPF, DKIM, DMARC", Value: "All verified"})
		data = platformmail.DomainReverifiedMessage{Base: base, DomainName: domain.DomainName}
	default:
		failedCheck := failedDNSRecordSummary(result)
		base.Status = platformmail.Status{Label: "Domain suspended", Tone: "critical"}
		base.Note = platformmail.Callout{Title: "Check that failed", Body: failedCheck}
		base.CTA = platformmail.CTA{Label: "Review DNS records", URL: dashboardURL}
		base.Facts = withChecks()
		data = platformmail.DomainSuspendedMessage{
			Base:        base,
			DomainName:  domain.DomainName,
			FailedCheck: failedCheck,
			CheckedOn:   platformmail.FormatDate(checkedAt),
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encode %s platform mail data: %w", kind, err)
	}
	resourceType := "domain"
	resourceID := domain.ID.String()
	if _, err := q.EnqueuePlatformMailJob(ctx, db.EnqueuePlatformMailJobParams{
		Kind:         string(kind),
		DedupeKey:    string(kind) + ":" + domain.ID.String() + ":" + checkedAt.UTC().Format(time.RFC3339),
		TenantID:     pgtype.UUID{Bytes: domain.TenantID, Valid: true},
		Recipient:    recipient,
		Payload:      payload,
		ResourceType: &resourceType,
		ResourceID:   &resourceID,
		MaxAttempts:  10,
		AvailableAt:  pgtype.Timestamptz{Time: checkedAt.UTC(), Valid: true},
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("enqueue %s platform mail: %w", kind, err)
	}
	return nil
}

// domainStatusNoticeKind maps a status transition to the notice it deserves.
func domainStatusNoticeKind(priorStatus, newStatus string) (platformmail.Kind, bool) {
	if priorStatus == newStatus {
		return "", false
	}
	switch {
	case newStatus == "verified" && priorStatus == "suspended":
		return platformmail.KindDomainReverified, true
	case newStatus == "verified":
		return platformmail.KindDomainVerified, true
	case newStatus == "suspended":
		return platformmail.KindDomainSuspended, true
	default:
		return "", false
	}
}

// domainNoticeRecipient resolves the address a domain notice goes to.
func domainNoticeRecipient(ctx context.Context, q db.Querier, tenantID uuid.UUID) (string, error) {
	state, err := q.GetTenantIdentityState(ctx, tenantID)
	if err != nil {
		return "", fmt.Errorf("load tenant identity state for domain notice: %w", err)
	}
	for _, candidate := range []*string{state.AccountOwnerEmail, state.DefaultUserEmail} {
		if candidate == nil {
			continue
		}
		if address := strings.TrimSpace(*candidate); address != "" {
			return address, nil
		}
	}
	// A platform-created tenant may have no owner address; its notice is skipped
	// rather than sent to a guessed mailbox.
	return "", nil
}

// failedDNSRecordSummary names the record a customer has to fix, in customer terms.
func failedDNSRecordSummary(result dnsVerificationResult) string {
	switch {
	case !result.SPFVerified:
		return "The bounce SPF record no longer resolves to the value mxRaven expects."
	case !result.DKIMMXR1Verified:
		return "The DKIM record for the mxr1 selector no longer matches the published key."
	case !result.DKIMMXR2Verified:
		return "The DKIM record for the mxr2 selector no longer matches the published key."
	case !result.DMARCVerified:
		return "The DMARC record is missing, or its policy is no longer p=quarantine or p=reject."
	default:
		return "A DNS record changed and the domain no longer passes verification."
	}
}

func verificationWord(verified bool) string {
	if verified {
		return "Verified"
	}
	return "Failed"
}

func dkimWord(mxr1, mxr2 bool) string {
	switch {
	case mxr1 && mxr2:
		return "Verified (mxr1, mxr2)"
	case mxr1:
		return "Failed (mxr2)"
	case mxr2:
		return "Failed (mxr1)"
	default:
		return "Failed"
	}
}

// enqueueProvisioningFailureNotice tells a workspace owner that setup stopped for
// good. It runs when the provisioning job has spent its last attempt, so the owner
// learns once rather than after every retry.
func enqueueProvisioningFailureNotice(ctx context.Context, q db.Querier, settings PlatformMailSettings, job db.WorkflowJob) error {
	if !settings.Enabled || job.JobType != "tenant_zitadel_provision" || !job.TenantID.Valid {
		return nil
	}
	tenantID := uuid.UUID(job.TenantID.Bytes)
	recipient, err := domainNoticeRecipient(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if recipient == "" {
		return nil
	}
	name := ""
	if workspace, err := q.GetCustomerWorkspaceByTenant(ctx, tenantID); err == nil {
		name = strings.TrimSpace(workspace.DisplayName)
	}
	if name == "" {
		name = "your workspace"
	}
	message := platformmail.WorkspaceProvisioningFailedMessage{
		Base: platformmail.Base{
			SupportEmail: settings.SupportAddress,
			SiteURL:      settings.SiteBaseURL,
			DashboardURL: strings.TrimRight(settings.DashboardBaseURL, "/") + "/workspaces",
			Status:       platformmail.Status{Label: "Setup incomplete", Tone: "critical"},
			Note: platformmail.Callout{
				Title: "What is affected",
				Body:  "Nobody can sign in until setup finishes, so nobody on your team can configure or use the workspace. Nothing has been lost: without a signed-in owner it cannot be configured, so it has not accepted any mail.",
			},
			Facts: []platformmail.Fact{
				{Label: "Workspace", Value: name},
				{Label: "Failed step", Value: "Creating the identity organization"},
				{Label: "Attempts", Value: platformmail.FormatCount(int64(job.AttemptCount))},
			},
		},
		WorkspaceName: name,
		FailedStep:    "creating the identity organization",
		Attempts:      platformmail.FormatCount(int64(job.AttemptCount)),
	}
	payload, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("encode provisioning failure notice: %w", err)
	}
	resourceType := "tenant_identity"
	resourceID := tenantID.String()
	if _, err := q.EnqueuePlatformMailJob(ctx, db.EnqueuePlatformMailJobParams{
		Kind:         string(platformmail.KindWorkspaceProvisioningFailed),
		DedupeKey:    "workspace_provisioning_failed:" + tenantID.String(),
		TenantID:     job.TenantID,
		Recipient:    recipient,
		Payload:      payload,
		ResourceType: &resourceType,
		ResourceID:   &resourceID,
		MaxAttempts:  10,
		AvailableAt:  pgtype.Timestamptz{Time: time.Now().UTC(), Valid: true},
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("enqueue provisioning failure notice: %w", err)
	}
	return nil
}
