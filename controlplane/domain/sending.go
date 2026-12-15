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

// ReplaceInput is a domain's writable configuration: where its DMARC reports go, empty for
// nowhere, and whether it sends.
type ReplaceInput struct {
	ReportAddress  string
	SendingEnabled bool
}

// Replace sets the domain's writable configuration. Switching sending off and on again undo each
// other: off removes only what switching it on added, and leaves the domain, its inbound route, and
// its sending-domain-policy grants.
func (s *Service) Replace(ctx context.Context, t tenant.Tenant, id uuid.UUID, in ReplaceInput) (db.Domain, error) {
	current, err := s.Get(ctx, t, id)
	if err != nil {
		return db.Domain{}, err
	}
	switch {
	case !in.SendingEnabled && in.ReportAddress != "":
		return db.Domain{}, invalidReportAddress("dmarc_report_address must be null when sending_enabled is false")
	case current.SendingEnabled && in.SendingEnabled:
		return s.ReplaceReportAddress(ctx, t, id, in.ReportAddress)
	case current.SendingEnabled:
		return s.disableSending(ctx, t, id)
	case in.SendingEnabled:
		return s.enableSending(ctx, t, id, in.ReportAddress)
	}
	return current, nil
}

// disableSending switches the domain's sending off and queues the removal of its platform records
// and DKIM keys, as deleting it does. It is refused while a job that publishes the domain's records
// is running, since that job could publish them again after the removal.
func (s *Service) disableSending(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.Domain, error) {
	var domain db.Domain
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := lockDomain(ctx, q, t.ID, id)
		if err != nil || !current.SendingEnabled {
			domain = current
			return err
		}
		if err := refuseWhileRunning(ctx, q, id, jobs.JobTypeDomainDNSProvision, jobs.JobTypeDomainDKIMRotate); err != nil {
			return err
		}
		domain, err = q.DemoteDomainFromSending(ctx, db.DemoteDomainFromSendingParams{ID: id, TenantID: t.ID})
		if err != nil {
			return fmt.Errorf("domain: switch sending off: %w", err)
		}
		return enqueueDeprovision(ctx, q, current, true)
	})
	if err != nil {
		return db.Domain{}, err
	}
	return domain, nil
}

// enableSending switches the domain's sending on again, as creating it does for an inbound-only
// domain: new DKIM keys, the platform's records, and a verification request. It is refused while
// the removal that switching sending off queued is still to run, since it would remove them again.
func (s *Service) enableSending(ctx context.Context, t tenant.Tenant, id uuid.UUID, reportAddress string) (db.Domain, error) {
	var domain db.Domain
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := lockDomain(ctx, q, t.ID, id)
		if err != nil {
			return err
		}
		report, err := normalizeDMARCReportAddress(reportAddress, current.DomainName)
		if err != nil {
			return err
		}
		if current.SendingEnabled {
			domain = current
			return nil
		}
		if err := refuseWhileCleanupPending(ctx, q, id); err != nil {
			return err
		}
		domain, err = q.PromoteDomainForSending(ctx, db.PromoteDomainForSendingParams{ID: id, TenantID: t.ID, DmarcReportAddress: report})
		if err != nil {
			return fmt.Errorf("domain: switch sending on: %w", err)
		}
		return nil
	})
	if err != nil {
		return db.Domain{}, err
	}
	s.publish(ctx, domain)
	return domain, nil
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

// refuseWhileRunning returns ErrDNSJobRunning when a worker is running one of the domain's jobs of
// these types. A job still waiting reads the domain when it starts and skips one that does not send.
func refuseWhileRunning(ctx context.Context, q db.Querier, id uuid.UUID, jobTypes ...string) error {
	for _, jobType := range jobTypes {
		running, err := q.WorkflowJobRunning(ctx, db.WorkflowJobRunningParams(domainJobKey(id, jobType)))
		if err != nil {
			return fmt.Errorf("domain: check for a running %s job: %w", jobType, err)
		}
		if running {
			return ErrDNSJobRunning
		}
	}
	return nil
}

// domainJobKey names the domain's job of a type, as domainJob enqueues it.
func domainJobKey(id uuid.UUID, jobType string) db.WorkflowJobOutstandingParams {
	key := jobs.DedupeKey(jobs.ResourceTypeDomain, id.String())
	return db.WorkflowJobOutstandingParams{JobType: jobType, DedupeKey: &key}
}
