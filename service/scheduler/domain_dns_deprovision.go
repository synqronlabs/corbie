// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	reconcile "corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
)

type domainKeyCleanupStore interface {
	DeleteDKIMKeys(ctx context.Context, tenantID, domainID uuid.UUID) error
}

type domainDNSDeprovisionDriver struct {
	logger   *slog.Logger
	queries  db.Querier
	dnsStore sendingDomainDNSStore
	keyStore domainKeyCleanupStore
}

func newDomainDNSDeprovisionDriver(logger *slog.Logger, queries db.Querier, dnsStore sendingDomainDNSStore, keyStore domainKeyCleanupStore) workflowDriver {
	return &domainDNSDeprovisionDriver{
		logger:   logger,
		queries:  queries,
		dnsStore: dnsStore,
		keyStore: keyStore,
	}
}

// Name implements the Name control-plane operation for the calling tenant.
func (d *domainDNSDeprovisionDriver) Name() string {
	return "domain-dns-deprovision"
}

// JobTypes implements the JobTypes control-plane operation for the calling tenant.
func (d *domainDNSDeprovisionDriver) JobTypes() []string {
	return []string{reconcile.JobTypeDomainDNSDeprovision}
}

// ScanInterval implements the ScanInterval control-plane operation for the calling tenant.
func (d *domainDNSDeprovisionDriver) ScanInterval() time.Duration {
	return 0
}

// Scan implements the Scan control-plane operation for the calling tenant.
func (d *domainDNSDeprovisionDriver) Scan(context.Context, func(context.Context, WorkflowEnqueueRequest) error) error {
	return nil
}

// SubscriptionSubjects implements the SubscriptionSubjects control-plane operation for the calling tenant.
func (d *domainDNSDeprovisionDriver) SubscriptionSubjects() []string {
	return nil
}

// RegisterSubscriptions implements the RegisterSubscriptions control-plane operation for the calling tenant.
func (d *domainDNSDeprovisionDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}

// ProcessJob implements the ProcessJob control-plane operation for the calling tenant.
func (d *domainDNSDeprovisionDriver) ProcessJob(ctx context.Context, job db.WorkflowJob) error {
	var payload reconcile.DomainDNSDeprovisionPayload
	if err := decodeJobPayload(job, &payload); err != nil {
		return err
	}

	return cleanupDomainDNS(ctx, d.queries, d.dnsStore, d.keyStore, payload)
}

func cleanupDomainDNS(ctx context.Context, queries db.Querier, dnsStore sendingDomainDNSStore, keyStore domainKeyCleanupStore, payload reconcile.DomainDNSDeprovisionPayload) error {
	domainID, err := uuid.Parse(payload.DomainID)
	if err != nil {
		return fmt.Errorf("parse domain id: %w", err)
	}
	tenantID, err := uuid.Parse(payload.TenantID)
	if err != nil {
		return fmt.Errorf("parse tenant id: %w", err)
	}

	if dnsStore == nil {
		return fmt.Errorf("domain DNS cleanup store is not configured")
	}
	if payload.SendingDisabled {
		sending, err := sendingAgain(ctx, queries, domainID)
		if err != nil || sending {
			return err
		}
	}
	if keyStore == nil {
		return fmt.Errorf("domain key cleanup store is not configured")
	}

	if err := dnsStore.DeleteSendingDomain(ctx, payload.VerificationToken); err != nil {
		return fmt.Errorf("delete platform DNS records: %w", err)
	}
	if err := keyStore.DeleteDKIMKeys(ctx, tenantID, domainID); err != nil {
		return fmt.Errorf("delete DKIM keys: %w", err)
	}

	return recordSystemAudit(ctx, queries, auditRecord{
		TenantID:     &tenantID,
		Action:       "domain.dns.deprovision",
		ResourceType: reconcile.ResourceTypeDomain,
		ResourceID:   domainID.String(),
		Status:       "success",
		Details: map[string]any{
			"domain_name": payload.DomainName,
		},
	})
}

// sendingAgain reports whether a domain whose sending was switched off sends again. The control
// plane refuses to switch it on while this job is outstanding, so this is a second guard: a domain
// that sends keeps the records and keys published for it.
func sendingAgain(ctx context.Context, queries db.Querier, domainID uuid.UUID) (bool, error) {
	domain, err := queries.GetDomain(ctx, domainID)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("load domain: %w", err)
	}
	return domain.SendingEnabled, nil
}
