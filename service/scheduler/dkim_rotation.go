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

	"corbie.sh/dns"
	reconcile "corbie.sh/jobs"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// DKIM key rotation (docs/design/dkim-rotation.md). The scheduler asks for a rotation of every
// verified sending domain whose active key is older than the interval; a workspace may ask for one
// through the API. This driver then writes a new key to the standby selector and publishes it, in a
// leased job per domain so that two scheduler replicas never write a domain's keys at once. The DNS
// verification driver completes the rotation once the standby verifies: it becomes the active
// selector, and the old key stays published as the standby.
const dkimRotationScanInterval = 5 * time.Minute

type dkimRotationStore interface {
	domainPublishReader
	RequestDueDKIMRotations(ctx context.Context, dueBefore time.Time) (int64, error)
	ListDomainsAwaitingDKIMRotationKey(ctx context.Context) ([]db.Domain, error)
	MarkDomainDKIMRotationPublished(ctx context.Context, arg db.MarkDomainDKIMRotationPublishedParams) (int64, error)
}

type dkimRotationJobPayload struct {
	DomainID string `json:"domain_id"`
}

type dkimRotationDriver struct {
	logger    *slog.Logger
	queries   dkimRotationStore
	tx        QueryTxRunner
	keyStore  domainKeyProvisioner
	dnsStore  sendingDomainDNSStore
	dnsConfig dns.DomainDNSConfig
	interval  time.Duration
	now       func() time.Time
}

func newDKIMRotationDriver(logger *slog.Logger, queries dkimRotationStore, keyStore domainKeyProvisioner, dnsStore sendingDomainDNSStore, dnsConfig dns.DomainDNSConfig, interval time.Duration) *dkimRotationDriver {
	return &dkimRotationDriver{
		logger: logger, queries: queries, keyStore: keyStore, dnsStore: dnsStore, dnsConfig: dnsConfig,
		interval: interval, now: time.Now,
	}
}

// withTx has the driver hold each domain in a transaction of tx while it writes the domain's keys
// and records (withDomainPublishLock).
func (d *dkimRotationDriver) withTx(tx QueryTxRunner) *dkimRotationDriver {
	d.tx = tx
	return d
}

func (d *dkimRotationDriver) Name() string                   { return "dkim-rotation" }
func (d *dkimRotationDriver) JobTypes() []string             { return []string{reconcile.JobTypeDomainDKIMRotate} }
func (d *dkimRotationDriver) ScanInterval() time.Duration    { return dkimRotationScanInterval }
func (d *dkimRotationDriver) SubscriptionSubjects() []string { return nil }
func (d *dkimRotationDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}

// Scan asks for the rotations that are due, then queues a job that publishes a new standby key for
// every rotation asked for. The verification scan completes each once DNS serves the key.
func (d *dkimRotationDriver) Scan(ctx context.Context, enqueue func(context.Context, WorkflowEnqueueRequest) error) error {
	requested, err := d.queries.RequestDueDKIMRotations(ctx, d.now().UTC().Add(-d.interval))
	if err != nil {
		return fmt.Errorf("request due DKIM rotations: %w", err)
	}
	if requested > 0 {
		d.logger.InfoContext(ctx, "requested scheduled DKIM rotations", "count", requested)
	}
	domains, err := d.queries.ListDomainsAwaitingDKIMRotationKey(ctx)
	if err != nil {
		return fmt.Errorf("list DKIM rotations awaiting a key: %w", err)
	}
	for _, domain := range domains {
		tenantID := domain.TenantID
		if err := enqueue(ctx, WorkflowEnqueueRequest{
			TenantID:      &tenantID,
			JobType:       reconcile.JobTypeDomainDKIMRotate,
			Payload:       dkimRotationJobPayload{DomainID: domain.ID.String()},
			ResourceType:  reconcile.ResourceTypeDomain,
			ResourceID:    domain.ID.String(),
			DedupeKey:     reconcile.DedupeKey(reconcile.ResourceTypeDomain, domain.ID.String()),
			TriggerSource: reconcile.TriggerSourcePeriodic,
		}); err != nil {
			return err
		}
	}
	return nil
}

// ProcessJob publishes a new standby key for a domain whose rotation still awaits one.
func (d *dkimRotationDriver) ProcessJob(ctx context.Context, job db.WorkflowJob) error {
	var payload dkimRotationJobPayload
	if err := decodeJobPayload(job, &payload); err != nil {
		return err
	}
	domainID, err := uuid.Parse(payload.DomainID)
	if err != nil {
		return fmt.Errorf("parse domain id: %w", err)
	}
	return withDomainPublishLock(ctx, d.tx, d.queries, domainID, func(q dkimRotationStore, domain db.Domain) error {
		if !domain.DkimRotationRequestedAt.Valid || domain.DkimRotationPublishedAt.Valid {
			return nil
		}
		return d.publishStandbyKey(ctx, q, domain)
	})
}

// publishStandbyKey replaces the standby selector's key, keeping the active one, and publishes
// both. A failure before the rotation is marked published only repeats this in the next job: the
// standby key signs nothing, so replacing it again is harmless.
func (d *dkimRotationDriver) publishStandbyKey(ctx context.Context, q dkimRotationStore, domain db.Domain) error {
	current, err := d.keyStore.GetDKIMPrivateKeys(ctx, domain.TenantID, domain.ID)
	if err != nil {
		return fmt.Errorf("read DKIM keys: %w", err)
	}
	privateKey, _, err := secrets.GenerateRSA2048DKIMKey()
	if err != nil {
		return err
	}
	standby := standbyDKIMSelector(activeDKIMSelector(domain))
	next := map[string]string{
		dkimSelector1 + "_private_key": privateKeyForSelector(current, dkimSelector1),
		dkimSelector2 + "_private_key": privateKeyForSelector(current, dkimSelector2),
	}
	next[standby+"_private_key"] = privateKey
	keys, err := dkimKeyPairSetFromPrivateKeys(next)
	if err != nil {
		return err
	}
	if err := d.keyStore.PutDKIMKeys(ctx, domain.TenantID, domain.ID, keys); err != nil {
		return fmt.Errorf("store DKIM keys: %w", err)
	}
	if err := d.dnsStore.PublishSendingDomain(ctx, dns.SendingDomainRecords{
		Token: domain.VerificationToken, DKIMActive: keys.Selector1TXT, DKIMStaging: keys.Selector2TXT, TTL: d.recordTTL(),
	}); err != nil {
		return fmt.Errorf("publish platform DNS records: %w", err)
	}
	if _, err := q.MarkDomainDKIMRotationPublished(ctx, db.MarkDomainDKIMRotationPublishedParams{
		ID: domain.ID, RequestedAt: domain.DkimRotationRequestedAt,
	}); err != nil {
		return fmt.Errorf("mark DKIM rotation published: %w", err)
	}
	return nil
}

func (d *dkimRotationDriver) recordTTL() uint32 {
	if d.dnsConfig.RecordTTL == 0 {
		return dns.DefaultTTL
	}
	return d.dnsConfig.RecordTTL
}

// completeDKIMRotation makes a rotation's verified standby the active selector. It applies only to
// the rotation and selector the verification read, so a concurrent change wins.
func (d *dnsVerificationDriver) completeDKIMRotation(ctx context.Context, domain db.Domain, result dnsVerificationResult) error {
	if !domain.DkimRotationPublishedAt.Valid || !result.DKIMStagingVerified {
		return nil
	}
	oldActive := activeDKIMSelector(domain)
	newActive := standbyDKIMSelector(oldActive)
	rotated, err := d.queries.CompleteDomainDKIMRotation(ctx, db.CompleteDomainDKIMRotationParams{
		ID:                domain.ID,
		NewActiveSelector: &newActive,
		OldActiveSelector: domain.DkimActiveSelector,
		OldActiveVerified: result.DKIMActiveVerified,
		PublishedAt:       domain.DkimRotationPublishedAt,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("complete DKIM rotation: %w", err)
	}
	return recordSystemAudit(ctx, d.queries, auditRecord{
		TenantID:     &domain.TenantID,
		Action:       "domain.dkim.rotate",
		ResourceType: reconcile.ResourceTypeDomain,
		ResourceID:   domain.ID.String(),
		Status:       "success",
		Details: map[string]any{
			"domain_name":     domain.DomainName,
			"active_selector": newActive,
			"rotated_at":      timestampString(rotated.DkimRotatedAt),
		},
	})
}

func timestampString(value time.Time) string {
	return value.UTC().Format(time.RFC3339)
}
