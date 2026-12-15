// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package domain is the control plane's domain resource: onboarding a workspace's sending domains,
// their DNS instructions and DKIM keys, and which submission listeners may send from them. It is
// the reference resource every other one copies (ARCHITECTURE.md, "Control plane").
package domain

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/dns"
	"corbie.sh/quota"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// tokenAttempts bounds how often creation draws a new verification token after a collision.
const tokenAttempts = 5

// Store is what the domain operations read outside a transaction. *db.Queries implements it.
type Store interface {
	GetDomainByTenant(ctx context.Context, arg db.GetDomainByTenantParams) (db.Domain, error)
	ListFilteredDomainsByTenant(ctx context.Context, arg db.ListFilteredDomainsByTenantParams) ([]db.Domain, error)
	UpdateDomainDMARCReportAddressByTenant(ctx context.Context, arg db.UpdateDomainDMARCReportAddressByTenantParams) (db.Domain, error)
	EnqueueWorkflowJob(ctx context.Context, arg db.EnqueueWorkflowJobParams) (db.WorkflowJob, error)
	GetListenerByTenant(ctx context.Context, arg db.GetListenerByTenantParams) (db.Listener, error)
	ListSubmissionListenerDomainGrants(ctx context.Context, listenerID uuid.UUID) ([]db.ListSubmissionListenerDomainGrantsRow, error)
	ListDomainSubmissionListenerGrants(ctx context.Context, arg db.ListDomainSubmissionListenerGrantsParams) ([]db.ListDomainSubmissionListenerGrantsRow, error)
	RequestDomainDKIMRotation(ctx context.Context, arg db.RequestDomainDKIMRotationParams) (db.Domain, error)
}

// KeyStore keeps a domain's DKIM private keys. *secrets.VaultDomainKeyStore implements it.
type KeyStore interface {
	PutDKIMKeys(ctx context.Context, tenantID, domainID uuid.UUID, keys secrets.DKIMKeyPairSet) error
}

// DNSStore publishes the platform's records for a sending domain. *dns.Store implements it.
type DNSStore interface {
	PublishSendingDomain(ctx context.Context, records dns.SendingDomainRecords) error
}

// Options are what a Service is built from. KeyGen defaults to RSA-2048 key pairs; the rest are
// required.
type Options struct {
	Store     Store
	Tx        api.TxRunner
	Keys      KeyStore
	DNS       DNSStore
	Publisher bus.Publisher
	DNSConfig dns.DomainDNSConfig
	KeyGen    func() (secrets.DKIMKeyPairSet, error)
	Logger    *slog.Logger
}

// Service holds the domain operations.
type Service struct {
	store     Store
	tx        api.TxRunner
	keys      KeyStore
	dns       DNSStore
	publisher bus.Publisher
	dnsConfig dns.DomainDNSConfig
	keygen    func() (secrets.DKIMKeyPairSet, error)
	logger    *slog.Logger
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil || opts.Keys == nil || opts.DNS == nil || opts.Publisher == nil || opts.Logger == nil {
		return nil, errors.New("domain: store, transactions, key store, DNS store, publisher, and logger are required")
	}
	s := &Service{
		store: opts.Store, tx: opts.Tx, keys: opts.Keys, dns: opts.DNS, publisher: opts.Publisher,
		dnsConfig: opts.DNSConfig, keygen: opts.KeyGen, logger: opts.Logger,
	}
	if s.keygen == nil {
		s.keygen = secrets.GenerateRSA2048DKIMKeyPairSet
	}
	return s, nil
}

// Outcome is what creating a domain did.
type Outcome int

const (
	// Created onboarded a new domain and published its DNS.
	Created Outcome = iota + 1
	// Promoted enabled sending on a domain the workspace had onboarded for inbound mail only.
	Promoted
	// Queued onboarded the domain, but its DNS could not be published now; a job retries it.
	Queued
)

// Create onboards a sending domain for the workspace, or enables sending on one it has onboarded
// for inbound mail only, then generates its DKIM keys and publishes the platform's records. When
// that fails the domain stands and a job retries the publishing.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, name, reportAddress string) (db.Domain, Outcome, error) {
	domainName, err := normalizeDomainName(name)
	if err != nil {
		return db.Domain{}, 0, err
	}
	report, err := normalizeDMARCReportAddress(reportAddress, domainName)
	if err != nil {
		return db.Domain{}, 0, err
	}
	var domain db.Domain
	outcome := Created
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		var promoted bool
		domain, promoted, err = claim(ctx, q, t.ID, domainName, report)
		if promoted {
			outcome = Promoted
		}
		return err
	})
	if err != nil {
		return db.Domain{}, 0, err
	}
	if queued := s.publish(ctx, domain); queued {
		return domain, Queued, nil
	}
	return domain, outcome, nil
}

// publish generates the sending domain's DKIM keys, publishes the platform's records, and asks for
// verification. When publishing fails the domain stands and a job retries it; publish reports
// whether it was queued.
//
// The writes run with the domain held (GetDomainByTenantForPublish), so switching its sending off
// waits for them and the removal it queues runs after them. A domain whose sending was switched off,
// or that was deleted, before the hold is not published.
func (s *Service) publish(ctx context.Context, domain db.Domain) bool {
	published := false
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		held, err := q.GetDomainByTenantForPublish(ctx, db.GetDomainByTenantForPublishParams{ID: domain.ID, TenantID: domain.TenantID})
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("domain: hold for publishing: %w", err)
		}
		if !held.SendingEnabled {
			return nil
		}
		published = true
		return s.provision(ctx, held)
	})
	if err != nil {
		s.log(ctx).ErrorContext(ctx, "domain DNS provisioning failed; queued reconciliation", "tenant_id", domain.TenantID, "domain_id", domain.ID, "err", err)
		s.enqueueProvision(ctx, domain)
		return true
	}
	if published {
		s.requestVerification(ctx, domain)
	}
	return false
}

// claim creates the domain, or promotes the workspace's inbound-only domain of the same name,
// with the workspace locked so two requests cannot both create it.
func claim(ctx context.Context, q db.Querier, tenantID uuid.UUID, domainName string, report *string) (db.Domain, bool, error) {
	if _, err := q.LockTenantForDomainCreate(ctx, tenantID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.Domain{}, false, tenant.ErrNotFound
		}
		return db.Domain{}, false, fmt.Errorf("domain: lock workspace: %w", err)
	}
	existing, err := q.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: domainName})
	switch {
	case err == nil && existing.SendingEnabled:
		return db.Domain{}, false, ErrAlreadyClaimed
	case err == nil:
		if err := refuseWhileCleanupPending(ctx, q, existing.ID); err != nil {
			return db.Domain{}, false, err
		}
		promoted, err := q.PromoteDomainForSending(ctx, db.PromoteDomainForSendingParams{ID: existing.ID, TenantID: tenantID, DmarcReportAddress: report})
		if err != nil {
			return db.Domain{}, false, fmt.Errorf("domain: promote for sending: %w", err)
		}
		return promoted, true, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return db.Domain{}, false, fmt.Errorf("domain: check for an existing domain: %w", err)
	}
	if err := checkQuota(ctx, q, tenantID); err != nil {
		return db.Domain{}, false, err
	}
	created, err := insert(ctx, q, tenantID, domainName, report)
	return created, false, err
}

// checkQuota refuses a new domain when the workspace has reached its domain limit.
func checkQuota(ctx context.Context, q db.Querier, tenantID uuid.UUID) error {
	enforcer, err := quota.New(q)
	if err != nil {
		return fmt.Errorf("domain: build quota enforcer: %w", err)
	}
	err = enforcer.CheckDomainCreate(ctx, tenantID)
	var exceeded *quota.Error
	if errors.As(err, &exceeded) {
		return ErrQuotaExceeded
	}
	if err != nil {
		return fmt.Errorf("domain: check quota: %w", err)
	}
	return nil
}

// insert creates the domain with a fresh verification token, drawing again on a collision.
func insert(ctx context.Context, q db.Querier, tenantID uuid.UUID, domainName string, report *string) (db.Domain, error) {
	var lastErr error
	for range tokenAttempts {
		token, err := verificationToken()
		if err != nil {
			return db.Domain{}, err
		}
		domain, err := q.CreateDomain(ctx, db.CreateDomainParams{TenantID: tenantID, DomainName: domainName, VerificationToken: token, DmarcReportAddress: report})
		switch {
		case err == nil:
			return domain, nil
		case errors.Is(err, pgx.ErrNoRows):
			// The insert requires an active workspace; this one closed after it was resolved.
			return db.Domain{}, tenant.ErrClosed
		case uniqueOn(err, constraintNameGloballyUnique), uniqueOn(err, constraintNameUniquePerOwner):
			return db.Domain{}, ErrAlreadyClaimed
		case !uniqueOn(err, constraintTokenUnique):
			return db.Domain{}, fmt.Errorf("domain: insert: %w", err)
		}
		lastErr = err
	}
	return db.Domain{}, fmt.Errorf("domain: exhausted verification token retries: %w", lastErr)
}

// verificationToken is a random token that names a domain's platform records.
func verificationToken() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("domain: generate verification token: %w", err)
	}
	return "v" + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw[:])), nil
}

// Get returns the workspace's domain.
func (s *Service) Get(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.Domain, error) {
	domain, err := s.store.GetDomainByTenant(ctx, db.GetDomainByTenantParams{ID: id, TenantID: t.ID})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Domain{}, ErrNotFound
	}
	if err != nil {
		return db.Domain{}, fmt.Errorf("domain: read: %w", err)
	}
	return domain, nil
}

// ReplaceReportAddress sets the address the domain's DMARC reports go to, empty for nowhere, which
// DNS verification then checks again. It is written with the domain locked, so it never lands on a
// domain whose sending a concurrent request switched off.
func (s *Service) ReplaceReportAddress(ctx context.Context, t tenant.Tenant, id uuid.UUID, reportAddress string) (db.Domain, error) {
	var updated db.Domain
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		current, err := lockDomain(ctx, q, t.ID, id)
		if err != nil {
			return err
		}
		if !current.SendingEnabled {
			return ErrSendingNotEnabled
		}
		updated, err = replaceReport(ctx, q, current, &reportAddress)
		return err
	})
	if err != nil {
		return db.Domain{}, err
	}
	s.requestVerification(ctx, updated)
	return updated, nil
}

// dkimRotationCooldown is how long after a rotation the next may start: the previous key stays
// published as the standby until then (config.MinDKIMRotationIntervalDays).
const dkimRotationCooldown = config.MinDKIMRotationIntervalDays * 24 * time.Hour

// RotateDKIMKey asks for a rotation of the domain's DKIM key. The scheduler writes a new key to
// the standby selector and publishes it, and makes it the active selector once it verifies
// (docs/design/dkim-rotation.md). The returned domain shows the rotation as requested.
func (s *Service) RotateDKIMKey(ctx context.Context, t tenant.Tenant, id uuid.UUID) (db.Domain, error) {
	domain, err := s.Get(ctx, t, id)
	if err != nil {
		return db.Domain{}, err
	}
	if !domain.SendingEnabled {
		return db.Domain{}, ErrSendingNotEnabled
	}
	requested, err := s.store.RequestDomainDKIMRotation(ctx, db.RequestDomainDKIMRotationParams{
		ID: id, TenantID: t.ID, CooldownBefore: time.Now().UTC().Add(-dkimRotationCooldown),
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.Domain{}, ErrDKIMRotationNotAllowed
	}
	if err != nil {
		return db.Domain{}, fmt.Errorf("domain: request DKIM rotation: %w", err)
	}
	return requested, nil
}

func (s *Service) log(ctx context.Context) *slog.Logger {
	return loggerWithTrace(s.logger, ctx)
}
