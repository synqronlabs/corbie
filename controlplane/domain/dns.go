package domain

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/dns"
	"corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// Instruction is one record the workspace publishes in its own DNS for a sending domain.
type Instruction struct {
	Purpose  string
	Name     string
	Type     string
	Value    string
	Verified bool
}

// Instructions are the records a sending domain needs in the workspace's DNS, pointing at the
// platform's records; an inbound-only domain needs none.
func (s *Service) Instructions(domain db.Domain) []Instruction {
	if !domain.SendingEnabled {
		return nil
	}
	zone := platformZone(s.dnsConfig.PlatformZone)
	dmarc := "v=DMARC1; p=quarantine"
	if domain.DmarcReportAddress != nil {
		dmarc += "; rua=mailto:" + *domain.DmarcReportAddress
	}
	token := domain.VerificationToken
	return []Instruction{
		{Purpose: "bounce_spf", Name: "bounces." + domain.DomainName, Type: "CNAME", Value: token + ".bounces." + zone, Verified: isTrue(domain.SpfVerified)},
		{Purpose: "dkim_active", Name: "s1._domainkey." + domain.DomainName, Type: "CNAME", Value: token + ".s1._domainkey.dkim." + zone, Verified: domain.DkimActiveVerified},
		{Purpose: "dkim_staging", Name: "s2._domainkey." + domain.DomainName, Type: "CNAME", Value: token + ".s2._domainkey.dkim." + zone, Verified: domain.DkimStagingVerified},
		{Purpose: "dmarc_policy", Name: "_dmarc." + domain.DomainName, Type: "TXT", Value: dmarc, Verified: isTrue(domain.DmarcVerified)},
	}
}

// platformZone is the configured zone the platform's records live in, or the default.
func platformZone(zone string) string {
	zone = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(zone)), ".")
	if zone == "" {
		return dns.DefaultZone
	}
	return zone
}

// provision generates the domain's DKIM keys, stores them, and publishes the platform's records.
func (s *Service) provision(ctx context.Context, domain db.Domain) error {
	keys, err := s.keygen()
	if err != nil {
		return err
	}
	if err := s.keys.PutDKIMKeys(ctx, domain.TenantID, domain.ID, keys); err != nil {
		return err
	}
	return s.dns.PublishSendingDomain(ctx, dns.SendingDomainRecords{
		Token: domain.VerificationToken, DKIMActive: keys.Selector1TXT, DKIMStaging: keys.Selector2TXT, TTL: s.dnsConfig.RecordTTL,
	})
}

// enqueueProvision asks the scheduler to provision the domain's DNS again. A failure is logged:
// the scheduler's periodic scan finds the domain anyway.
func (s *Service) enqueueProvision(ctx context.Context, domain db.Domain) {
	payload, err := json.Marshal(struct {
		DomainID string `json:"domain_id"`
	}{DomainID: domain.ID.String()})
	if err == nil {
		_, err = s.store.EnqueueWorkflowJob(ctx, domainJob(domain, jobs.JobTypeDomainDNSProvision, payload))
	}
	if err != nil {
		s.log(ctx).ErrorContext(ctx, "enqueue domain DNS provision workflow failed", "tenant_id", domain.TenantID, "domain_id", domain.ID, "err", err)
	}
}

// requestVerification asks DNS verification to check the domain now. A failure is logged: the
// periodic verification checks it later.
func (s *Service) requestVerification(ctx context.Context, domain db.Domain) {
	message := &events.DNSVerificationRequested{
		DomainId: domain.ID.String(), TenantId: domain.TenantID.String(), DomainName: domain.DomainName,
		VerificationToken: domain.VerificationToken, RequestedAtUtc: time.Now().UTC().Unix(),
	}
	if err := s.publisher.Publish(ctx, jobs.SubjectDNSVerificationRequested, message); err != nil {
		s.log(ctx).ErrorContext(ctx, "publish DNS verification request failed", "tenant_id", domain.TenantID, "domain_id", domain.ID, "err", err)
	}
}

// domainJob is a workflow job about the domain, deduplicated per domain.
func domainJob(domain db.Domain, jobType string, payload []byte) db.EnqueueWorkflowJobParams {
	resourceType, resourceID := jobs.ResourceTypeDomain, domain.ID.String()
	dedupe := jobs.DedupeKey(resourceType, resourceID)
	return db.EnqueueWorkflowJobParams{
		TenantID: pgtype.UUID{Bytes: domain.TenantID, Valid: true}, JobType: jobType, Payload: payload,
		ResourceType: &resourceType, ResourceID: &resourceID, DedupeKey: &dedupe, TriggerSource: jobs.TriggerSourceAPI,
	}
}

func isTrue(value *bool) bool { return value != nil && *value }

func loggerWithTrace(logger *slog.Logger, ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(logger, ctx)
}
