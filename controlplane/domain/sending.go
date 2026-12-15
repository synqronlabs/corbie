// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package domain

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
)

// ReplaceInput is a domain's writable configuration: where its DMARC reports go, nil for nowhere,
// and whether it sends.
type ReplaceInput struct {
	ReportAddress  *string
	SendingEnabled bool
}

// sendingChange is what a replace changed that needs work after it commits.
type sendingChange int

const (
	unchanged sendingChange = iota
	reportReplaced
	sendingSwitchedOn
)

// Replace sets the domain's writable configuration. Switching sending off and on again undo each
// other: off removes only what switching it on added, and leaves the domain, its inbound route, and
// its sending-domain-policy grants. The change is chosen and written with the domain locked, so a
// concurrent switch can neither be undone by this one nor make it write a stale state.
func (s *Service) Replace(ctx context.Context, t tenant.Tenant, id uuid.UUID, in ReplaceInput) (db.Domain, error) {
	if !in.SendingEnabled && in.ReportAddress != nil {
		return db.Domain{}, invalidReportAddress("dmarc_report_address must be null when sending_enabled is false")
	}
	var domain db.Domain
	change := unchanged
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := lockDomain(ctx, q, t.ID, id)
		if err != nil {
			return err
		}
		switch {
		case current.SendingEnabled && in.SendingEnabled:
			domain, err = replaceReport(ctx, q, current, in.ReportAddress)
			change = reportReplaced
		case current.SendingEnabled:
			domain, err = disableSending(ctx, q, current)
		case in.SendingEnabled:
			domain, err = enableSending(ctx, q, current, in.ReportAddress)
			change = sendingSwitchedOn
		default:
			domain = current
		}
		return err
	})
	if err != nil {
		return db.Domain{}, err
	}
	switch change {
	case reportReplaced:
		s.requestVerification(ctx, domain)
	case sendingSwitchedOn:
		// Only the call that switched sending on publishes, so two concurrent switches cannot
		// generate and publish keys twice.
		s.publish(ctx, domain)
	case unchanged:
	}
	return domain, nil
}

// replaceReport sets where the locked sending domain's DMARC reports go; DNS verification then
// checks it again.
func replaceReport(ctx context.Context, q db.Querier, current db.Domain, reportAddress *string) (db.Domain, error) {
	report, err := normalizeDMARCReportAddress(valueOf(reportAddress), current.DomainName)
	if err != nil {
		return db.Domain{}, err
	}
	updated, err := q.UpdateDomainDMARCReportAddressByTenant(ctx, db.UpdateDomainDMARCReportAddressByTenantParams{
		DmarcReportAddress: report, ID: current.ID, TenantID: current.TenantID,
	})
	if err != nil {
		return db.Domain{}, fmt.Errorf("domain: update report address: %w", err)
	}
	return updated, nil
}

// disableSending switches the locked domain's sending off and queues the removal of its platform
// records and DKIM keys, as deleting it does. A publication in flight holds the domain, so the lock
// that got here waited for it, and the removal runs after its writes.
func disableSending(ctx context.Context, q db.Querier, current db.Domain) (db.Domain, error) {
	domain, err := q.DemoteDomainFromSending(ctx, db.DemoteDomainFromSendingParams{ID: current.ID, TenantID: current.TenantID})
	if err != nil {
		return db.Domain{}, fmt.Errorf("domain: switch sending off: %w", err)
	}
	return domain, enqueueDeprovision(ctx, q, current, true)
}

// enableSending switches the locked domain's sending on again, as creating it does for an
// inbound-only domain; the caller then generates new DKIM keys, publishes the platform's records,
// and asks for verification. It is refused while the removal that switching sending off queued is
// still to run, since it would remove them again.
func enableSending(ctx context.Context, q db.Querier, current db.Domain, reportAddress *string) (db.Domain, error) {
	report, err := normalizeDMARCReportAddress(valueOf(reportAddress), current.DomainName)
	if err != nil {
		return db.Domain{}, err
	}
	if err := refuseWhileCleanupPending(ctx, q, current.ID); err != nil {
		return db.Domain{}, err
	}
	domain, err := q.PromoteDomainForSending(ctx, db.PromoteDomainForSendingParams{ID: current.ID, TenantID: current.TenantID, DmarcReportAddress: report})
	if err != nil {
		return db.Domain{}, fmt.Errorf("domain: switch sending on: %w", err)
	}
	return domain, nil
}

func valueOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// lockDomain reads the workspace's domain and holds it for the rest of the transaction, so two
// switches of the same domain run one after the other.
func lockDomain(ctx context.Context, q db.Querier, tenantID, id uuid.UUID) (db.Domain, error) {
	domain, err := q.GetDomainByTenantForUpdate(ctx, db.GetDomainByTenantForUpdateParams{ID: id, TenantID: tenantID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Domain{}, ErrNotFound
	}
	if err != nil {
		return db.Domain{}, fmt.Errorf("domain: lock: %w", err)
	}
	return domain, nil
}

// refuseWhileCleanupPending returns ErrSendingCleanupPending while the removal queued by switching
// the domain's sending off is still to run: it would remove the records and keys switching sending
// on publishes.
func refuseWhileCleanupPending(ctx context.Context, q db.Querier, id uuid.UUID) error {
	outstanding, err := q.WorkflowJobOutstanding(ctx, domainJobKey(id, jobs.JobTypeDomainDNSDeprovision))
	if err != nil {
		return fmt.Errorf("domain: check for a pending DNS removal: %w", err)
	}
	if outstanding {
		return ErrSendingCleanupPending
	}
	return nil
}

// domainJobKey names the domain's job of a type, as domainJob enqueues it.
func domainJobKey(id uuid.UUID, jobType string) db.WorkflowJobOutstandingParams {
	key := jobs.DedupeKey(jobs.ResourceTypeDomain, id.String())
	return db.WorkflowJobOutstandingParams{JobType: jobType, DedupeKey: &key}
}
