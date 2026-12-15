// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/synqronlabs/raven/dkim"

	eventsapi "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/dns"
	reconcile "corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
)

const (
	dnsVerificationScanInterval = 5 * time.Minute
	// A domain has two DKIM selectors; domains.dkim_active_selector names the one that signs, and
	// the other is the standby a rotation writes its new key to.
	dkimSelector1 = "s1"
	dkimSelector2 = "s2"
)

type dnsVerificationJobPayload struct {
	DomainID string `json:"domain_id"`
}

type dnsVerificationDriver struct {
	logger       *slog.Logger
	queries      db.Querier
	dns          config.ControlPlaneDNS
	dnsChecker   dnsChecker
	domainKeys   domainKeyReader
	platformMail PlatformMailSettings
	txRunner     QueryTxRunner
}

// Name implements the Name control-plane operation for the calling tenant.
func (d *dnsVerificationDriver) Name() string {
	return "dns-verification"
}

// JobTypes implements the JobTypes control-plane operation for the calling tenant.
func (d *dnsVerificationDriver) JobTypes() []string {
	return []string{reconcile.JobTypeDomainDNSVerify}
}

// ScanInterval implements the ScanInterval control-plane operation for the calling tenant.
func (d *dnsVerificationDriver) ScanInterval() time.Duration {
	return dnsVerificationScanInterval
}

// Scan implements the Scan control-plane operation for the calling tenant.
func (d *dnsVerificationDriver) Scan(ctx context.Context, enqueue func(context.Context, WorkflowEnqueueRequest) error) error {
	domains, err := d.queries.ListDomains(ctx)
	if err != nil {
		return err
	}

	for _, domain := range domains {
		tenantID := domain.TenantID
		if err := enqueue(ctx, WorkflowEnqueueRequest{
			TenantID:      &tenantID,
			JobType:       reconcile.JobTypeDomainDNSVerify,
			Payload:       dnsVerificationJobPayload{DomainID: domain.ID.String()},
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
func (d *dnsVerificationDriver) SubscriptionSubjects() []string {
	return []string{reconcile.SubjectDNSVerificationRequested}
}

// RegisterSubscriptions implements the RegisterSubscriptions control-plane operation for the calling tenant.
func (d *dnsVerificationDriver) RegisterSubscriptions(ctx context.Context, svc *Service) ([]jetstream.ConsumeContext, error) {
	if svc.messagingClient == nil {
		return nil, nil
	}

	consumer, err := svc.subscribeDNSVerificationRequests(ctx, func(ctx context.Context, msg *eventsapi.DNSVerificationRequested) error {
		domainID, err := uuid.Parse(msg.GetDomainId())
		if err != nil {
			return fmt.Errorf("parse domain id: %w", err)
		}

		tenantID, err := uuid.Parse(msg.GetTenantId())
		if err != nil {
			return fmt.Errorf("parse tenant id: %w", err)
		}

		return svc.EnqueueWorkflowJob(ctx, WorkflowEnqueueRequest{
			TenantID:      &tenantID,
			JobType:       reconcile.JobTypeDomainDNSVerify,
			Payload:       dnsVerificationJobPayload{DomainID: domainID.String()},
			ResourceType:  reconcile.ResourceTypeDomain,
			ResourceID:    domainID.String(),
			DedupeKey:     reconcile.DedupeKey(reconcile.ResourceTypeDomain, domainID.String()),
			TriggerSource: reconcile.TriggerSourceNATS,
		})
	})
	if err != nil {
		return nil, err
	}

	return []jetstream.ConsumeContext{consumer}, nil
}

// ProcessJob implements the ProcessJob control-plane operation for the calling tenant.
func (d *dnsVerificationDriver) ProcessJob(ctx context.Context, job db.WorkflowJob) error {
	var payload dnsVerificationJobPayload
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

	result, err := d.verifyDomain(ctx, domain)
	if err != nil {
		return err
	}

	recorded, err := d.recordVerification(ctx, domain, result)
	if err != nil || !recorded {
		// A result for a state that has since changed is dropped with its notice and audit; the
		// change asks for a fresh check where it needs one.
		return err
	}

	if err := d.completeDKIMRotation(ctx, domain, result); err != nil {
		return err
	}

	if stringValue(domain.Status) != result.Status || boolValue(domain.SpfVerified) != result.SPFVerified || boolValue(domain.DkimVerified) != result.DKIMVerified || boolValue(domain.DmarcVerified) != result.DMARCVerified {
		return recordSystemAudit(ctx, d.queries, auditRecord{
			TenantID:     &domain.TenantID,
			Action:       "domain.dns.reconcile",
			ResourceType: reconcile.ResourceTypeDomain,
			ResourceID:   domain.ID.String(),
			Status:       "success",
			Details: map[string]any{
				"domain_name":           domain.DomainName,
				"spf_verified":          result.SPFVerified,
				"dkim_verified":         result.DKIMVerified,
				"dkim_active_verified":  result.DKIMActiveVerified,
				"dkim_staging_verified": result.DKIMStagingVerified,
				"dmarc_verified":        result.DMARCVerified,
				"arc_ready":             result.DKIMVerified,
				"domain_status":         result.Status,
			},
		})
	}

	return nil
}

// recordVerification stores the verification result and reports whether it did. A status change
// and its notice commit together, so a notice is never lost to a failure after the transition was
// recorded, and a notice is never queued for a transition that rolled back. The result is stored
// only over the state it was checked against: once sending is switched off, the report address
// replaced, or a later check recorded, it is dropped, so a late success cannot restore what a
// change cleared.
func (d *dnsVerificationDriver) recordVerification(ctx context.Context, domain db.Domain, result dnsVerificationResult) (bool, error) {
	updateParams := db.UpdateDomainVerificationParams{
		ID:                   domain.ID,
		SpfVerified:          new(result.SPFVerified),
		DkimActiveVerified:   result.DKIMActiveVerified,
		DkimStagingVerified:  result.DKIMStagingVerified,
		DkimVerified:         new(result.DKIMVerified),
		DmarcVerified:        new(result.DMARCVerified),
		Status:               stringPtr(result.Status),
		CheckedReportAddress: domain.DmarcReportAddress,
		CheckedAt:            domain.DnsLastCheckedAt,
	}
	priorStatus := stringValue(domain.Status)
	recorded := true
	err := d.runInTx(ctx, func(q db.Querier) error {
		updated, err := q.UpdateDomainVerification(ctx, updateParams)
		if errors.Is(err, pgx.ErrNoRows) {
			recorded = false
			return nil
		}
		if err != nil {
			return fmt.Errorf("update domain verification: %w", err)
		}
		if priorStatus == result.Status {
			return nil
		}
		return enqueueDomainStatusNotice(ctx, q, d.platformMail, updated, priorStatus, result)
	})
	return recorded && err == nil, err
}

type dnsVerificationResult struct {
	SPFVerified         bool
	DKIMActiveVerified  bool
	DKIMStagingVerified bool
	DKIMVerified        bool
	DMARCVerified       bool
	Status              string
}

func (d *dnsVerificationDriver) verifyDomain(ctx context.Context, domain db.Domain) (dnsVerificationResult, error) {
	spfVerified, err := d.verifySPF(ctx, domain)
	if err != nil {
		return dnsVerificationResult{}, err
	}

	dkimActiveVerified, dkimStagingVerified, err := d.verifyDKIM(ctx, domain)
	if err != nil {
		return dnsVerificationResult{}, err
	}
	// The standby must verify too, except while a rotation's new standby key reaches DNS: the
	// active key alone signs, so a domain mid-rotation keeps sending.
	dkimVerified := dkimActiveVerified && (dkimStagingVerified || dkimRotationPropagating(domain, time.Now()))

	dmarcVerified, err := d.verifyDMARC(ctx, domain)
	if err != nil {
		return dnsVerificationResult{}, err
	}

	status := "pending"
	if spfVerified && dkimVerified && dmarcVerified {
		status = "verified"
	} else if stringValue(domain.Status) == "verified" || stringValue(domain.Status) == "suspended" {
		status = "suspended"
	}

	return dnsVerificationResult{
		SPFVerified:         spfVerified,
		DKIMActiveVerified:  dkimActiveVerified,
		DKIMStagingVerified: dkimStagingVerified,
		DKIMVerified:        dkimVerified,
		DMARCVerified:       dmarcVerified,
		Status:              status,
	}, nil
}

func (d *dnsVerificationDriver) verifySPF(ctx context.Context, domain db.Domain) (bool, error) {
	platformZone := normalizeHostname(d.dns.PlatformZone)
	customerHost := "bounces." + domain.DomainName
	expectedCustomerTarget := domain.VerificationToken + ".bounces." + platformZone
	customerVerified, err := d.verifyCNAME(ctx, customerHost, expectedCustomerTarget)
	if err != nil || !customerVerified {
		return customerVerified, err
	}

	records, err := d.lookupTXT(ctx, expectedCustomerTarget)
	if err != nil {
		return false, fmt.Errorf("lookup spf TXT %q: %w", expectedCustomerTarget, err)
	}
	if !hasValidEffectiveSPF(records) {
		return false, nil
	}
	mxRecords, err := d.lookupMX(ctx, expectedCustomerTarget)
	if err != nil {
		return false, fmt.Errorf("lookup bounce MX %q: %w", expectedCustomerTarget, err)
	}
	return hasExpectedMX(mxRecords, d.dns.InboundSMTPHostname, dns.BounceMXPriority), nil
}

func (d *dnsVerificationDriver) verifyDKIM(ctx context.Context, domain db.Domain) (bool, bool, error) {
	if d.domainKeys == nil {
		return false, false, errors.New("domain key reader is not configured")
	}

	platformZone := normalizeHostname(d.dns.PlatformZone)
	privateKeys, err := d.domainKeys.GetDKIMPrivateKeys(ctx, domain.TenantID, domain.ID)
	if err != nil {
		return false, false, fmt.Errorf("load DKIM private keys: %w", err)
	}

	active := activeDKIMSelector(domain)
	activeVerified, err := d.verifyDKIMSelector(ctx, domain, platformZone, privateKeys, active)
	if err != nil {
		return false, false, err
	}
	stagingVerified, err := d.verifyDKIMSelector(ctx, domain, platformZone, privateKeys, standbyDKIMSelector(active))
	if err != nil {
		return false, false, err
	}
	return activeVerified, stagingVerified, nil
}

func (d *dnsVerificationDriver) verifyDKIMSelector(
	ctx context.Context,
	domain db.Domain,
	platformZone string,
	privateKeys map[string]string,
	selector string,
) (bool, error) {
	customerHost := fmt.Sprintf("%s._domainkey.%s", selector, domain.DomainName)
	expectedCustomerTarget := fmt.Sprintf("%s.%s._domainkey.dkim.%s", domain.VerificationToken, selector, platformZone)
	customerVerified, err := d.verifyCNAME(ctx, customerHost, expectedCustomerTarget)
	if err != nil || !customerVerified {
		return customerVerified, err
	}

	records, err := d.lookupTXT(ctx, expectedCustomerTarget)
	if err != nil {
		return false, fmt.Errorf("lookup dkim TXT %q: %w", expectedCustomerTarget, err)
	}
	record, valid, err := parseSingleDKIMRecord(records)
	if err != nil {
		return false, fmt.Errorf("parse dkim TXT %q: %w", expectedCustomerTarget, err)
	}
	if !valid {
		return false, nil
	}
	expectedRecord, err := expectedDKIMRecordFromPrivateKey(privateKeyForSelector(privateKeys, selector))
	if err != nil {
		return false, fmt.Errorf("build expected DKIM record for selector %q: %w", selector, err)
	}
	return dkimRecordsMatch(record, expectedRecord), nil
}

func (d *dnsVerificationDriver) verifyDMARC(ctx context.Context, domain db.Domain) (bool, error) {
	records, err := d.lookupTXT(ctx, "_dmarc."+domain.DomainName)
	if err != nil {
		return false, fmt.Errorf("lookup dmarc TXT %q: %w", "_dmarc."+domain.DomainName, err)
	}

	for _, record := range records {
		if validDMARCRecord(record, stringValue(domain.DmarcReportAddress)) {
			return true, nil
		}
	}

	return false, nil
}

func validDMARCRecord(record, expectedReportAddress string) bool {
	tags := make(map[string]string)
	for part := range strings.SplitSeq(record, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		tags[strings.ToLower(strings.TrimSpace(key))] = strings.ToLower(strings.TrimSpace(value))
	}
	if tags["v"] != "dmarc1" || (tags["p"] != "reject" && tags["p"] != "quarantine") {
		return false
	}
	expectedReportAddress = strings.ToLower(strings.TrimSpace(expectedReportAddress))
	if expectedReportAddress == "" {
		return true
	}
	for destination := range strings.SplitSeq(tags["rua"], ",") {
		value := strings.TrimSpace(destination)
		value = strings.TrimPrefix(value, "mailto:")
		if address, _, ok := strings.Cut(value, "!"); ok {
			value = address
		}
		if value == expectedReportAddress {
			return true
		}
	}
	return false
}

func (d *dnsVerificationDriver) verifyCNAME(ctx context.Context, host, expectedTarget string) (bool, error) {
	value, err := d.dnsChecker.LookupCNAME(ctx, host)
	if err != nil {
		if isNotFoundDNSError(err) {
			return false, nil
		}
		return false, err
	}

	return normalizeHostname(value) == normalizeHostname(expectedTarget), nil
}

func (d *dnsVerificationDriver) lookupTXT(ctx context.Context, host string) ([]string, error) {
	records, err := d.dnsChecker.LookupTXT(ctx, host)
	if err != nil {
		if isNotFoundDNSError(err) {
			return nil, nil
		}
		return nil, err
	}

	return records, nil
}

func (d *dnsVerificationDriver) lookupMX(ctx context.Context, host string) ([]*net.MX, error) {
	records, err := d.dnsChecker.LookupMX(ctx, host)
	if err != nil {
		if isNotFoundDNSError(err) {
			return nil, nil
		}
		return nil, err
	}
	return records, nil
}

// netLookup is the part of *net.Resolver the checker uses.
type netLookup interface {
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupTXT(ctx context.Context, name string) ([]string, error)
}

// netResolverDNSChecker reads customer DNS through the system resolver. Every name is made
// absolute first: a relative name with fewer dots than the resolver's ndots is tried under each
// search domain before itself, and a search domain can answer for it. In a pod (ndots:5) on OCI,
// the VCN's search domain is under oraclevcn.com, where public DNS answers every TXT query with
// Oracle's DMARC record.
type netResolverDNSChecker struct {
	resolver netLookup
}

func newNetDNSChecker() dnsChecker {
	return &netResolverDNSChecker{resolver: net.DefaultResolver}
}

// LookupCNAME implements the LookupCNAME control-plane operation for the calling tenant.
func (c *netResolverDNSChecker) LookupCNAME(ctx context.Context, host string) (string, error) {
	return c.resolver.LookupCNAME(ctx, absoluteName(host))
}

// LookupMX implements the LookupMX control-plane operation for the calling tenant.
func (c *netResolverDNSChecker) LookupMX(ctx context.Context, host string) ([]*net.MX, error) {
	return c.resolver.LookupMX(ctx, absoluteName(host))
}

// LookupTXT implements the LookupTXT control-plane operation for the calling tenant.
func (c *netResolverDNSChecker) LookupTXT(ctx context.Context, host string) ([]string, error) {
	return c.resolver.LookupTXT(ctx, absoluteName(host))
}

// absoluteName returns name with exactly one trailing dot, which tells the resolver not to apply
// its search list.
func absoluteName(name string) string {
	return strings.TrimRight(strings.TrimSpace(name), ".") + "."
}

func normalizeHostname(value string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
}

func normalizeTXT(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

func isNotFoundDNSError(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

func boolValue(value *bool) bool {
	return value != nil && *value
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func hasValidEffectiveSPF(records []string) bool {
	record, ok := singleSPFRecord(records)
	if !ok {
		return false
	}
	tokens := strings.Fields(record)
	if len(tokens) == 0 || tokens[0] != "v=spf1" {
		return false
	}
	for _, token := range tokens[1:] {
		if spfTermPasses(token) {
			return true
		}
	}
	return false
}

// singleSPFRecord is the one normalized SPF record among the TXT records; none, or more than one,
// is not a valid SPF policy.
func singleSPFRecord(records []string) (string, bool) {
	spfRecords := make([]string, 0, 1)
	for _, record := range records {
		normalized := normalizeTXT(record)
		if strings.HasPrefix(normalized, "v=spf1 ") || normalized == "v=spf1" {
			spfRecords = append(spfRecords, normalized)
		}
	}
	if len(spfRecords) != 1 {
		return "", false
	}
	return spfRecords[0], true
}

// spfTermPasses reports whether an SPF term can authorize a sender: a redirect, or a mechanism
// that names hosts with the pass qualifier (explicit or implied). all never counts.
func spfTermPasses(token string) bool {
	trimmed := strings.TrimLeft(token, "+-~?")
	switch {
	case trimmed == "", trimmed == "all":
		return false
	case strings.HasPrefix(trimmed, "redirect="):
		return true
	case strings.HasPrefix(trimmed, "ip4:"),
		strings.HasPrefix(trimmed, "ip6:"),
		strings.HasPrefix(trimmed, "include:"),
		strings.HasPrefix(trimmed, "exists:"),
		strings.HasPrefix(trimmed, "a"),
		strings.HasPrefix(trimmed, "mx"):
		return !strings.HasPrefix(token, "-") && !strings.HasPrefix(token, "~") && !strings.HasPrefix(token, "?")
	}
	return false
}

func hasExpectedMX(records []*net.MX, expectedHost string, expectedPriority uint16) bool {
	if len(records) != 1 || records[0] == nil {
		return false
	}
	return records[0].Pref == expectedPriority &&
		normalizeHostname(records[0].Host) == normalizeHostname(expectedHost)
}

func parseSingleDKIMRecord(records []string) (*dkim.Record, bool, error) {
	var parsed *dkim.Record
	for _, value := range records {
		record, isDKIM, err := dkim.ParseRecord(value)
		if err != nil {
			if isDKIM {
				return nil, false, err
			}
			continue
		}
		if !isDKIM {
			continue
		}
		if parsed != nil {
			return nil, false, errors.New("multiple DKIM TXT records found")
		}
		parsed = record
	}

	if parsed == nil {
		return nil, false, nil
	}

	return parsed, true, nil
}

func expectedDKIMRecordFromPrivateKey(privateKeyPEM string) (*dkim.Record, error) {
	block, _ := pem.Decode([]byte(privateKeyPEM))
	if block == nil {
		return nil, errors.New("invalid PEM block")
	}

	privateKey, err := x509.ParsePKCS1PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse PKCS1 private key: %w", err)
	}

	return &dkim.Record{
		Version:   "DKIM1",
		Key:       "rsa",
		PublicKey: &privateKey.PublicKey,
	}, nil
}

func dkimRecordsMatch(actual, expected *dkim.Record) bool {
	actualKey, ok := actual.PublicKey.(*rsa.PublicKey)
	if !ok {
		return false
	}
	expectedKey, ok := expected.PublicKey.(*rsa.PublicKey)
	if !ok {
		return false
	}

	return actual.Version == expected.Version &&
		strings.EqualFold(actual.Key, expected.Key) &&
		actualKey.E == expectedKey.E &&
		actualKey.N.Cmp(expectedKey.N) == 0
}

func privateKeyForSelector(keys map[string]string, selector string) string {
	return keys[selector+"_private_key"]
}

// activeDKIMSelector is the selector the domain signs with, as the signer reads it.
func activeDKIMSelector(domain db.Domain) string {
	if domain.DkimActiveSelector != nil && strings.TrimSpace(*domain.DkimActiveSelector) == dkimSelector2 {
		return dkimSelector2
	}
	return dkimSelector1
}

// dkimRotationPropagation bounds how long a rotation's unverified standby key leaves the domain
// verified on its active key alone. A standby that has not verified by then is a broken record,
// which suspends the domain as it would without a rotation.
const dkimRotationPropagation = 48 * time.Hour

// dkimRotationPropagating reports whether the domain's rotation published its new standby key less
// than dkimRotationPropagation ago.
func dkimRotationPropagating(domain db.Domain, now time.Time) bool {
	published := domain.DkimRotationPublishedAt
	return published.Valid && now.Sub(published.Time) < dkimRotationPropagation
}

// standbyDKIMSelector is the selector that is not active.
func standbyDKIMSelector(active string) string {
	if active == dkimSelector2 {
		return dkimSelector1
	}
	return dkimSelector2
}

// runInTx runs fn inside a transaction, or against the plain querier when no
// runner is configured.
func (d *dnsVerificationDriver) runInTx(ctx context.Context, fn func(db.Querier) error) error {
	if d.txRunner == nil {
		return fn(d.queries)
	}
	return d.txRunner.RunInTx(ctx, fn)
}
