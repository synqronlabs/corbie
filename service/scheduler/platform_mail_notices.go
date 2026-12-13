// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/systemmail"
)

// PlatformMailSettings carries the platform mail identity and the addresses and
// links a notice shows.
//
// The scheduler both produces notices and sends the queue, so it needs the
// submission transport as well as the addresses; the transport is nil in an
// environment that does not send, which leaves queued jobs queued.
type PlatformMailSettings struct {
	Enabled          bool
	Transport        systemmail.Transport
	FromAddress      string
	ReplyToAddress   string
	SupportAddress   string
	SiteBaseURL      string
	DashboardBaseURL string
	// ConfirmationBaseURL is the dashboard page that consumes a forwarding
	// destination token; the token travels in the fragment.
	ConfirmationBaseURL string
}

// domainNotice is one status notice ready to queue: the kind, the dedupe key every owner's job
// extends, and the encoded message both carry.
type domainNotice struct {
	kind       systemmail.Kind
	dedupeKey  string
	payload    []byte
	resourceID string
	queuedAt   time.Time
}

// enqueueDomainStatusNotice queues the notice for a domain whose verification
// status just changed, once per active owner with an address. A scan that finds
// no change queues nothing, because the caller only reaches here on a transition.
func enqueueDomainStatusNotice(ctx context.Context, q db.Querier, settings PlatformMailSettings, domain db.Domain, priorStatus, newStatus string, result dnsVerificationResult, checkedAt time.Time) error {
	if !settings.Enabled {
		return nil
	}
	kind, ok := domainStatusNoticeKind(priorStatus, newStatus)
	if !ok {
		return nil
	}
	notice, err := buildDomainNotice(settings, domain, kind, checkedAt, result)
	if err != nil {
		return err
	}
	owners, err := q.ListActiveWorkspaceOwnerEmails(ctx, domain.TenantID)
	if err != nil {
		return fmt.Errorf("load workspace owners for domain notice: %w", err)
	}
	for _, owner := range owners {
		if err := notice.enqueue(ctx, q, domain.TenantID, owner); err != nil {
			return err
		}
	}
	return nil
}

// buildDomainNotice renders the message a domain status transition sends. Every owner receives the
// same body, so it is encoded once per transition rather than once per recipient.
func buildDomainNotice(settings PlatformMailSettings, domain db.Domain, kind systemmail.Kind, checkedAt time.Time, result dnsVerificationResult) (domainNotice, error) {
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
			systemmail.Fact{Label: "DKIM", Value: dkimWord(result.DKIMActiveVerified, result.DKIMStagingVerified)},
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
		return domainNotice{}, fmt.Errorf("encode %s system mail data: %w", kind, err)
	}
	return domainNotice{
		kind:       kind,
		dedupeKey:  string(kind) + ":" + domain.ID.String() + ":" + checkedAt.UTC().Format(time.RFC3339),
		payload:    payload,
		resourceID: domain.ID.String(),
		queuedAt:   checkedAt,
	}, nil
}

// enqueue queues one owner's copy of a notice. The queue is unique on kind and dedupe key, so each
// owner's job carries its own key and an owner whose job is already scheduled does not stop the
// others: the conflict is reported as no row and dropped here.
func (n domainNotice) enqueue(ctx context.Context, q db.Querier, tenantID uuid.UUID, owner db.ListActiveWorkspaceOwnerEmailsRow) error {
	address := strings.TrimSpace(owner.Email)
	if address == "" {
		return nil
	}
	resourceType := "domain"
	if _, err := q.EnqueueSystemMailJob(ctx, db.EnqueueSystemMailJobParams{
		Kind:         string(n.kind),
		DedupeKey:    n.dedupeKey + ":" + owner.UserID.String(),
		TenantID:     &tenantID,
		Recipient:    address,
		Payload:      n.payload,
		ResourceType: &resourceType,
		ResourceID:   &n.resourceID,
		MaxAttempts:  10,
		AvailableAt:  pgtype.Timestamptz{Time: n.queuedAt.UTC(), Valid: true},
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("enqueue %s system mail: %w", n.kind, err)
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

// noticeDate renders an instant the way a customer reads it. systemmail's own formatter moved to
// cloud with the hosted kinds, and a domain notice keeps the same text.
func noticeDate(value time.Time) string {
	return value.UTC().Format("2 January 2006")
}

// failedDNSRecordSummary names the record a customer has to fix, in customer terms.
func failedDNSRecordSummary(result dnsVerificationResult) string {
	switch {
	case !result.SPFVerified:
		return "The bounce SPF record no longer resolves to the value Corbie expects."
	case !result.DKIMActiveVerified:
		return "The DKIM record for the s1 selector no longer matches the published key."
	case !result.DKIMStagingVerified:
		return "The DKIM record for the s2 selector no longer matches the published key."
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

func dkimWord(active, staging bool) string {
	switch {
	case active && staging:
		return "Verified (s1, s2)"
	case active:
		return "Failed (s2)"
	case staging:
		return "Failed (s1)"
	default:
		return "Failed"
	}
}
