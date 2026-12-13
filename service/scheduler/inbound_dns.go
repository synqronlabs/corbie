// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/config"
	reconcile "corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
)

type inboundRouteDNSJobPayload struct {
	RouteID string `json:"route_id"`
}

type inboundRouteDNSVerificationDriver struct {
	logger     *slog.Logger
	queries    db.Querier
	dns        config.ControlPlaneDNS
	dnsChecker dnsChecker
}

func newInboundRouteDNSVerificationDriver(logger *slog.Logger, queries db.Querier, dns config.ControlPlaneDNS, checker dnsChecker) workflowDriver {
	return &inboundRouteDNSVerificationDriver{logger: logger, queries: queries, dns: dns, dnsChecker: checker}
}

// Name implements the Name control-plane operation for the calling tenant.
func (d *inboundRouteDNSVerificationDriver) Name() string { return "inbound-route-dns-verification" }

// JobTypes implements the JobTypes control-plane operation for the calling tenant.
func (d *inboundRouteDNSVerificationDriver) JobTypes() []string {
	return []string{reconcile.JobTypeInboundRouteDNSVerify}
}

// ScanInterval implements the ScanInterval control-plane operation for the calling tenant.
func (d *inboundRouteDNSVerificationDriver) ScanInterval() time.Duration {
	return dnsVerificationScanInterval
}

// Scan implements the Scan control-plane operation for the calling tenant.
func (d *inboundRouteDNSVerificationDriver) Scan(ctx context.Context, enqueue func(context.Context, WorkflowEnqueueRequest) error) error {
	routes, err := d.queries.ListInboundRoutesForDNSVerification(ctx)
	if err != nil {
		return fmt.Errorf("list inbound routes for DNS verification: %w", err)
	}
	for _, route := range routes {
		tenantID := route.TenantID
		if err := enqueue(ctx, WorkflowEnqueueRequest{
			TenantID: &tenantID, JobType: reconcile.JobTypeInboundRouteDNSVerify,
			Payload: inboundRouteDNSJobPayload{RouteID: route.ID.String()}, ResourceType: reconcile.ResourceTypeInboundRoute,
			ResourceID: route.ID.String(), DedupeKey: reconcile.DedupeKey(reconcile.ResourceTypeInboundRoute, route.ID.String()),
			TriggerSource: reconcile.TriggerSourcePeriodic,
		}); err != nil {
			return fmt.Errorf("enqueue inbound route %s DNS verification: %w", route.ID, err)
		}
	}
	return nil
}

// SubscriptionSubjects implements the SubscriptionSubjects control-plane operation for the calling tenant.
func (d *inboundRouteDNSVerificationDriver) SubscriptionSubjects() []string { return nil }

// RegisterSubscriptions implements the RegisterSubscriptions control-plane operation for the calling tenant.
func (d *inboundRouteDNSVerificationDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}

// ProcessJob implements the ProcessJob control-plane operation for the calling tenant.
func (d *inboundRouteDNSVerificationDriver) ProcessJob(ctx context.Context, job db.WorkflowJob) error {
	var payload inboundRouteDNSJobPayload
	if err := decodeJobPayload(job, &payload); err != nil {
		return err
	}
	routeID, err := uuid.Parse(payload.RouteID)
	if err != nil {
		return fmt.Errorf("parse inbound route id: %w", err)
	}
	route, err := d.queries.GetInboundRoute(ctx, routeID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load inbound route: %w", err)
	}

	txtVerified, err := d.verifyTXT(ctx, route)
	if err != nil {
		return fmt.Errorf("verify inbound route TXT: %w", err)
	}
	mxVerified, err := d.verifyMX(ctx, route.DomainName)
	if err != nil {
		return fmt.Errorf("verify inbound route MX: %w", err)
	}
	status := "pending"
	if txtVerified && mxVerified {
		status = "verified"
	} else if route.InboundVerificationStatus == "verified" || route.InboundVerificationStatus == "suspended" {
		status = "suspended"
	}
	if _, err := d.queries.UpdateInboundRouteDNSVerification(ctx, db.UpdateInboundRouteDNSVerificationParams{
		InboundTxtVerified: txtVerified, InboundMxVerified: mxVerified, InboundVerificationStatus: status,
		ID: route.ID, TenantID: route.TenantID,
	}); err != nil {
		return fmt.Errorf("update inbound route DNS verification: %w", err)
	}
	if route.InboundTxtVerified == txtVerified && route.InboundMxVerified == mxVerified && route.InboundVerificationStatus == status {
		return nil
	}
	return recordSystemAudit(ctx, d.queries, auditRecord{
		TenantID: &route.TenantID, Action: "inbound_route.dns.reconcile", ResourceType: reconcile.ResourceTypeInboundRoute,
		ResourceID: route.ID.String(), Status: "success", Details: map[string]any{
			"domain_name": route.DomainName, "txt_verified": txtVerified, "mx_verified": mxVerified, "verification_status": status,
		},
	})
}

func (d *inboundRouteDNSVerificationDriver) verifyTXT(ctx context.Context, route db.InboundRoute) (bool, error) {
	host := "_corbie-inbound." + route.DomainName
	records, err := d.dnsChecker.LookupTXT(ctx, host)
	if err != nil {
		if isNotFoundDNSError(err) {
			return false, nil
		}
		return false, fmt.Errorf("lookup TXT %q: %w", host, err)
	}
	expected := "corbie-inbound=" + route.InboundVerificationToken
	for _, record := range records {
		if strings.TrimSpace(record) == expected {
			return true, nil
		}
	}
	return false, nil
}

func (d *inboundRouteDNSVerificationDriver) verifyMX(ctx context.Context, domain string) (bool, error) {
	records, err := d.dnsChecker.LookupMX(ctx, domain)
	if err != nil {
		if isNotFoundDNSError(err) {
			return false, nil
		}
		return false, fmt.Errorf("lookup MX %q: %w", domain, err)
	}
	expected := normalizeHostname(d.dns.InboundSMTPHostname)
	for _, record := range records {
		if record != nil && normalizeHostname(record.Host) == expected {
			return true, nil
		}
	}
	return false, nil
}
