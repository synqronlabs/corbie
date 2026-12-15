// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package domain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
)

// Delete removes the workspace's domain and its inbound route, and queues the removal of the
// platform's records for a sending domain.
func (s *Service) Delete(ctx context.Context, t tenant.Tenant, id uuid.UUID) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		domain, err := q.GetDomainByTenant(ctx, db.GetDomainByTenantParams{ID: id, TenantID: t.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("domain: read: %w", err)
		}
		if err := deleteInboundRoute(ctx, q, domain); err != nil {
			return err
		}
		if err := q.DeleteDomain(ctx, domain.ID); err != nil {
			return fmt.Errorf("domain: delete: %w", err)
		}
		if !domain.SendingEnabled {
			return nil
		}
		return enqueueDeprovision(ctx, q, domain, false)
	})
}

// enqueueDeprovision queues the removal of the sending domain's platform records and DKIM keys,
// after the domain is deleted or, with sendingDisabled, its sending switched off.
func enqueueDeprovision(ctx context.Context, q db.Querier, domain db.Domain, sendingDisabled bool) error {
	payload, err := json.Marshal(jobs.DomainDNSDeprovisionPayload{
		DomainID: domain.ID.String(), TenantID: domain.TenantID.String(), DomainName: domain.DomainName, VerificationToken: domain.VerificationToken,
		SendingDisabled: sendingDisabled,
	})
	if err != nil {
		return fmt.Errorf("domain: encode DNS deprovision payload: %w", err)
	}
	if _, err := q.EnqueueWorkflowJob(ctx, domainJob(domain, jobs.JobTypeDomainDNSDeprovision, payload)); err != nil {
		return fmt.Errorf("domain: enqueue DNS deprovision: %w", err)
	}
	return nil
}

// deleteInboundRoute removes the inbound route for the domain's name when the same workspace owns
// it.
func deleteInboundRoute(ctx context.Context, q db.Querier, domain db.Domain) error {
	route, err := q.GetInboundRouteByDomain(ctx, domain.DomainName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("domain: read inbound route: %w", err)
	}
	if route.TenantID != domain.TenantID {
		return nil
	}
	if err := q.DeleteInboundRoute(ctx, route.ID); err != nil {
		return fmt.Errorf("domain: delete inbound route: %w", err)
	}
	return nil
}
