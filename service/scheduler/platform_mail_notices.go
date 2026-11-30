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
	"corbie.sh/systemmail"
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
	base := systemmail.Base{
		SupportEmail: settings.SupportAddress,
		SiteURL:      settings.SiteBaseURL,
		DashboardURL: dashboardURL,
	}
	facts := []systemmail.Fact{
		{Label: "Domain", Value: domain.DomainName},
		{Label: "Checked on", Value: noticeDate(checkedAt)},
	}
	withChecks := func() []systemmail.Fact {
		return append(append([]systemmail.Fact{}, facts...),
			systemmail.Fact{Label: "SPF", Value: verificationWord(result.SPFVerified)},
			systemmail.Fact{Label: "DKIM", Value: dkimWord(result.DKIMMXR1Verified, result.DKIMMXR2Verified)},
			systemmail.Fact{Label: "DMARC", Value: verificationWord(result.DMARCVerified)},
		)
	}
	var data any
	switch kind {
	case systemmail.KindDomainVerified:
		base.Status = systemmail.Status{Label: "Domain verified", Tone: "positive"}
		base.CTA = systemmail.CTA{Label: "Open domains", URL: dashboardURL}
		base.Facts = withChecks()
		data = systemmail.DomainVerifiedMessage{Base: base, DomainName: domain.DomainName}
	case systemmail.KindDomainReverified:
		base.Status = systemmail.Status{Label: "Domain restored", Tone: "positive"}
		base.CTA = systemmail.CTA{Label: "Open domains", URL: dashboardURL}
		base.Facts = append(append([]systemmail.Fact{}, facts...), systemmail.Fact{Label: "SPF, DKIM, DMARC", Value: "All verified"})
		data = systemmail.DomainReverifiedMessage{Base: base, DomainName: domain.DomainName}
	default:
		failedCheck := failedDNSRecordSummary(result)
		base.Status = systemmail.Status{Label: "Domain suspended", Tone: "critical"}
		base.Note = systemmail.Callout{Title: "Check that failed", Body: failedCheck}
		base.CTA = systemmail.CTA{Label: "Review DNS records", URL: dashboardURL}
		base.Facts = withChecks()
		data = systemmail.DomainSuspendedMessage{
			Base:        base,
			DomainName:  domain.DomainName,
			FailedCheck: failedCheck,
			CheckedOn:   noticeDate(checkedAt),
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return fmt.Errorf("encode %s system mail data: %w", kind, err)
	}
	resourceType := "domain"
	resourceID := domain.ID.String()
	if _, err := q.EnqueueSystemMailJob(ctx, db.EnqueueSystemMailJobParams{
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
		return fmt.Errorf("enqueue %s system mail: %w", kind, err)
	}
	return nil
}

// domainStatusNoticeKind maps a status transition to the notice it deserves.
func domainStatusNoticeKind(priorStatus, newStatus string) (systemmail.Kind, bool) {
	if priorStatus == newStatus {
		return "", false
	}
	switch {
	case newStatus == "verified" && priorStatus == "suspended":
		return systemmail.KindDomainReverified, true
	case newStatus == "verified":
		return systemmail.KindDomainVerified, true
	case newStatus == "suspended":
		return systemmail.KindDomainSuspended, true
	default:
		return "", false
	}
}

// domainNoticeRecipient resolves the address a domain notice goes to.
func domainNoticeRecipient(ctx context.Context, q db.Querier, tenantID uuid.UUID) (string, error) {
	owners, err := q.ListActiveWorkspaceOwnerEmails(ctx, tenantID)
	if err != nil {
		return "", fmt.Errorf("load workspace owners for domain notice: %w", err)
	}
	if len(owners) == 0 {
		// A workspace may have no owner address; its notice is skipped rather
		// than sent to a guessed mailbox.
		return "", nil
	}
	return strings.TrimSpace(owners[0].Email), nil
}

// noticeDate renders an instant the way a customer reads it. systemmail's own formatter moved to
// cloud with the hosted kinds, and a domain notice keeps the same text.
func noticeDate(value time.Time) string {
	return value.UTC().Format("2 January 2006")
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
