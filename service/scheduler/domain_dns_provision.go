package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/config"
	controlplane "corbie.sh/controlplane"
	dnsstore "corbie.sh/dns"
	reconcile "corbie.sh/jobs"
	secretstore "corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

const domainDNSProvisionScanInterval = 5 * time.Minute

type domainDNSProvisionJobPayload struct {
	DomainID string `json:"domain_id"`
}

type domainKeyProvisioner interface {
	domainKeyReader
	PutDKIMKeys(ctx context.Context, tenantID, domainID uuid.UUID, keys controlplane.DKIMKeyPairSet) error
}

type sendingDomainDNSStore interface {
	PublishSendingDomain(ctx context.Context, records dnsstore.SendingDomainRecords) error
	DeleteSendingDomain(ctx context.Context, token string) error
}

type domainDNSProvisionDriver struct {
	logger    *slog.Logger
	queries   db.Querier
	dnsStore  sendingDomainDNSStore
	keyStore  domainKeyProvisioner
	dnsConfig controlplane.DomainDNSConfig
}

func newDomainDNSProvisionDriver(logger *slog.Logger, queries db.Querier, dnsStore sendingDomainDNSStore, keyStore domainKeyProvisioner, dnsConfig controlplane.DomainDNSConfig) workflowDriver {
	return &domainDNSProvisionDriver{
		logger:    logger,
		queries:   queries,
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

	domain, err := d.queries.GetDomain(ctx, domainID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load domain: %w", err)
	}
	if !domain.SendingEnabled {
		return nil
	}

	keys, err := d.ensureDKIMKeys(ctx, domain)
	if err != nil {
		return err
	}

	if err := d.dnsStore.PublishSendingDomain(ctx, dnsstore.SendingDomainRecords{
		Token:       domain.VerificationToken,
		DKIMActive:  keys.MXR1TXT,
		DKIMStaging: keys.MXR2TXT,
		TTL:         d.recordTTL(),
	}); err != nil {
		return fmt.Errorf("publish platform DNS records: %w", err)
	}

	if err := d.enqueueDNSVerification(ctx, domain); err != nil {
		return err
	}

	return recordSystemAudit(ctx, d.queries, auditRecord{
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

func (d *domainDNSProvisionDriver) ensureDKIMKeys(ctx context.Context, domain db.Domain) (controlplane.DKIMKeyPairSet, error) {
	privateKeys, err := d.keyStore.GetDKIMPrivateKeys(ctx, domain.TenantID, domain.ID)
	if err == nil {
		keys, err := dkimKeyPairSetFromPrivateKeys(privateKeys)
		if err != nil {
			return controlplane.DKIMKeyPairSet{}, err
		}
		return keys, nil
	}

	if !errors.Is(err, secretstore.ErrNotFound) {
		return controlplane.DKIMKeyPairSet{}, fmt.Errorf("read existing DKIM keys: %w", err)
	}
	keys, genErr := controlplane.GenerateRSA2048DKIMKeyPairSet()
	if genErr != nil {
		return controlplane.DKIMKeyPairSet{}, fmt.Errorf("generate DKIM keys after read failure %q: %w", err.Error(), genErr)
	}
	if putErr := d.keyStore.PutDKIMKeys(ctx, domain.TenantID, domain.ID, keys); putErr != nil {
		return controlplane.DKIMKeyPairSet{}, fmt.Errorf("store DKIM keys after read failure %q: %w", err.Error(), putErr)
	}
	return keys, nil
}

func dkimKeyPairSetFromPrivateKeys(privateKeys map[string]string) (controlplane.DKIMKeyPairSet, error) {
	mxr1Private := privateKeyForSelector(privateKeys, dkimSelectorActive)
	mxr1TXT, err := dkimTXTFromPrivateKey(mxr1Private)
	if err != nil {
		return controlplane.DKIMKeyPairSet{}, fmt.Errorf("build mxr1 DKIM TXT: %w", err)
	}

	mxr2Private := privateKeyForSelector(privateKeys, dkimSelectorStaging)
	mxr2TXT, err := dkimTXTFromPrivateKey(mxr2Private)
	if err != nil {
		return controlplane.DKIMKeyPairSet{}, fmt.Errorf("build mxr2 DKIM TXT: %w", err)
	}

	return controlplane.DKIMKeyPairSet{
		MXR1PrivateKeyPEM: mxr1Private,
		MXR2PrivateKeyPEM: mxr2Private,
		MXR1TXT:           mxr1TXT,
		MXR2TXT:           mxr2TXT,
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

func (d *domainDNSProvisionDriver) enqueueDNSVerification(ctx context.Context, domain db.Domain) error {
	payload, err := marshalPayload(dnsVerificationJobPayload{DomainID: domain.ID.String()})
	if err != nil {
		return err
	}

	_, err = d.queries.EnqueueWorkflowJob(ctx, db.EnqueueWorkflowJobParams{
		TenantID:      pgtype.UUID{Bytes: domain.TenantID, Valid: true},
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
		return dnsstore.DefaultTTL
	}
	return d.dnsConfig.RecordTTL
}

func controlPlaneDNSConfig(cfg config.ControlPlaneDNS) controlplane.DomainDNSConfig {
	recordTTL := dnsstore.DefaultTTL
	if cfg.RecordTTLSeconds > 0 {
		recordTTL = uint32(cfg.RecordTTLSeconds) // #nosec G115 -- TTL is validated config
	}
	if recordTTL == 0 {
		recordTTL = dnsstore.DefaultTTL
	}
	return controlplane.DomainDNSConfig{
		PlatformZone:        cfg.PlatformZone,
		InboundSMTPHostname: cfg.InboundSMTPHostname,
		RecordTTL:           recordTTL,
	}
}
