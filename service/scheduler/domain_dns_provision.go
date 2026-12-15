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

	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/config"
	"corbie.sh/dns"
	reconcile "corbie.sh/jobs"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

const domainDNSProvisionScanInterval = 5 * time.Minute

type domainDNSProvisionJobPayload struct {
	DomainID string `json:"domain_id"`
}

type domainKeyProvisioner interface {
	domainKeyReader
	PutDKIMKeys(ctx context.Context, tenantID, domainID uuid.UUID, keys secrets.DKIMKeyPairSet) error
}

type sendingDomainDNSStore interface {
	PublishSendingDomain(ctx context.Context, records dns.SendingDomainRecords) error
	DeleteSendingDomain(ctx context.Context, token string) error
}

type domainDNSProvisionDriver struct {
	logger    *slog.Logger
	queries   db.Querier
	tx        QueryTxRunner
	dnsStore  sendingDomainDNSStore
	keyStore  domainKeyProvisioner
	dnsConfig dns.DomainDNSConfig
}

func newDomainDNSProvisionDriver(logger *slog.Logger, queries db.Querier, tx QueryTxRunner, dnsStore sendingDomainDNSStore, keyStore domainKeyProvisioner, dnsConfig dns.DomainDNSConfig) workflowDriver {
	return &domainDNSProvisionDriver{
		logger:    logger,
		queries:   queries,
		tx:        tx,
		dnsStore:  dnsStore,
		keyStore:  keyStore,
		dnsConfig: dnsConfig,
	}
}

// Name implements the Name control-plane operation for the calling tenant.
func (d *domainDNSProvisionDriver) Name() string {
	return "domain-dns-provision"
}

// JobTypes implements the JobTypes control-plane operation for the calling tenant.
func (d *domainDNSProvisionDriver) JobTypes() []string {
	return []string{reconcile.JobTypeDomainDNSProvision}
}

// ScanInterval implements the ScanInterval control-plane operation for the calling tenant.
func (d *domainDNSProvisionDriver) ScanInterval() time.Duration {
	return domainDNSProvisionScanInterval
}

// Scan implements the Scan control-plane operation for the calling tenant.
func (d *domainDNSProvisionDriver) Scan(ctx context.Context, enqueue func(context.Context, WorkflowEnqueueRequest) error) error {
	domains, err := d.queries.ListDomains(ctx)
	if err != nil {
		return err
	}

	for _, domain := range domains {
		tenantID := domain.TenantID
		if err := enqueue(ctx, WorkflowEnqueueRequest{
			TenantID:      &tenantID,
			JobType:       reconcile.JobTypeDomainDNSProvision,
			Payload:       domainDNSProvisionJobPayload{DomainID: domain.ID.String()},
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

// SubscriptionSubjects implements the SubscriptionSubjects control-plane operation for the calling tenant.
func (d *domainDNSProvisionDriver) SubscriptionSubjects() []string {
	return nil
}

// RegisterSubscriptions implements the RegisterSubscriptions control-plane operation for the calling tenant.
func (d *domainDNSProvisionDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}

// ProcessJob implements the ProcessJob control-plane operation for the calling tenant.
func (d *domainDNSProvisionDriver) ProcessJob(ctx context.Context, job db.WorkflowJob) error {
	var payload domainDNSProvisionJobPayload
	if err := decodeJobPayload(job, &payload); err != nil {
		return err
	}

	domainID, err := uuid.Parse(payload.DomainID)
	if err != nil {
		return fmt.Errorf("parse domain id: %w", err)
	}

	return withDomainPublishLock(ctx, d.tx, d.queries, domainID, func(q db.Querier, domain db.Domain) error {
		return d.publish(ctx, q, domain)
	})
}

// publish writes the domain's DKIM keys and platform records and asks for verification, while
// withDomainPublishLock holds the domain.
func (d *domainDNSProvisionDriver) publish(ctx context.Context, q db.Querier, domain db.Domain) error {
	keys, err := d.ensureDKIMKeys(ctx, domain)
	if err != nil {
		return err
	}

	if err := d.dnsStore.PublishSendingDomain(ctx, dns.SendingDomainRecords{
		Token:       domain.VerificationToken,
		DKIMActive:  keys.Selector1TXT,
		DKIMStaging: keys.Selector2TXT,
		TTL:         d.recordTTL(),
	}); err != nil {
		return fmt.Errorf("publish platform DNS records: %w", err)
	}

	if err := d.enqueueDNSVerification(ctx, q, domain); err != nil {
		return err
	}

	return recordSystemAudit(ctx, q, auditRecord{
		TenantID:     &domain.TenantID,
		Action:       "domain.dns.provision",
		ResourceType: reconcile.ResourceTypeDomain,
		ResourceID:   domain.ID.String(),
		Status:       "success",
		Details: map[string]any{
			"domain_name": domain.DomainName,
		},
	})
}

func (d *domainDNSProvisionDriver) ensureDKIMKeys(ctx context.Context, domain db.Domain) (secrets.DKIMKeyPairSet, error) {
	privateKeys, err := d.keyStore.GetDKIMPrivateKeys(ctx, domain.TenantID, domain.ID)
	if err == nil {
		keys, err := dkimKeyPairSetFromPrivateKeys(privateKeys)
		if err != nil {
			return secrets.DKIMKeyPairSet{}, err
		}
		return keys, nil
	}

	if !errors.Is(err, secrets.ErrNotFound) {
		return secrets.DKIMKeyPairSet{}, fmt.Errorf("read existing DKIM keys: %w", err)
	}
	keys, genErr := secrets.GenerateRSA2048DKIMKeyPairSet()
	if genErr != nil {
		return secrets.DKIMKeyPairSet{}, fmt.Errorf("generate DKIM keys after read failure %q: %w", err.Error(), genErr)
	}
	if putErr := d.keyStore.PutDKIMKeys(ctx, domain.TenantID, domain.ID, keys); putErr != nil {
		return secrets.DKIMKeyPairSet{}, fmt.Errorf("store DKIM keys after read failure %q: %w", err.Error(), putErr)
	}
	return keys, nil
}

func dkimKeyPairSetFromPrivateKeys(privateKeys map[string]string) (secrets.DKIMKeyPairSet, error) {
	selector1Private := privateKeyForSelector(privateKeys, dkimSelector1)
	selector1TXT, err := dkimTXTFromPrivateKey(selector1Private)
	if err != nil {
		return secrets.DKIMKeyPairSet{}, fmt.Errorf("build s1 DKIM TXT: %w", err)
	}

	selector2Private := privateKeyForSelector(privateKeys, dkimSelector2)
	selector2TXT, err := dkimTXTFromPrivateKey(selector2Private)
	if err != nil {
		return secrets.DKIMKeyPairSet{}, fmt.Errorf("build s2 DKIM TXT: %w", err)
	}

	return secrets.DKIMKeyPairSet{
		Selector1PrivateKeyPEM: selector1Private,
		Selector2PrivateKeyPEM: selector2Private,
		Selector1TXT:           selector1TXT,
		Selector2TXT:           selector2TXT,
	}, nil
}

func dkimTXTFromPrivateKey(privateKey string) (string, error) {
	record, err := expectedDKIMRecordFromPrivateKey(privateKey)
	if err != nil {
		return "", err
	}
	txt, err := record.ToTXT()
	if err != nil {
		return "", err
	}
	return txt, nil
}

func (d *domainDNSProvisionDriver) enqueueDNSVerification(ctx context.Context, q db.Querier, domain db.Domain) error {
	payload, err := marshalPayload(dnsVerificationJobPayload{DomainID: domain.ID.String()})
	if err != nil {
		return err
	}

	_, err = q.EnqueueWorkflowJob(ctx, db.EnqueueWorkflowJobParams{
		TenantID:      &domain.TenantID,
		JobType:       reconcile.JobTypeDomainDNSVerify,
		Payload:       payload,
		ResourceType:  stringPtr(reconcile.ResourceTypeDomain),
		ResourceID:    stringPtr(domain.ID.String()),
		DedupeKey:     stringPtr(reconcile.DedupeKey(reconcile.ResourceTypeDomain, domain.ID.String())),
		TriggerSource: reconcile.TriggerSourceAPI,
	})
	if err != nil {
		return fmt.Errorf("enqueue DNS verification workflow: %w", err)
	}
	return nil
}

func (d *domainDNSProvisionDriver) recordTTL() uint32 {
	if d.dnsConfig.RecordTTL == 0 {
		return dns.DefaultTTL
	}
	return d.dnsConfig.RecordTTL
}

func controlPlaneDNSConfig(cfg config.ControlPlaneDNS) dns.DomainDNSConfig {
	recordTTL := dns.DefaultTTL
	if cfg.RecordTTLSeconds > 0 {
		recordTTL = uint32(cfg.RecordTTLSeconds) // #nosec G115 -- TTL is validated config
	}
	if recordTTL == 0 {
		recordTTL = dns.DefaultTTL
	}
	return dns.DomainDNSConfig{
		PlatformZone:        cfg.PlatformZone,
		InboundSMTPHostname: cfg.InboundSMTPHostname,
		RecordTTL:           recordTTL,
	}
}
