// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	messaging "corbie.sh/bus"
	"corbie.sh/config"
	db "corbie.sh/store/postgres/gen"
)

// Local development submission-server defaults: loopback addr, test domain,
// output dir, demo credentials, and stream. Never used in production.
const (
	DefaultDevelopmentAddr      = "127.0.0.1:2587"
	DefaultDevelopmentDomain    = "submit.example.test"
	DefaultDevelopmentOutputDir = "temp/smtp-submission-dev"
	DefaultDevelopmentUsername  = "crb_tx_demo"
	DefaultDevelopmentPassword  = "dev-secret"
	DefaultDevelopmentStream    = "transactional"
)

var (
	defaultDevelopmentTenantID   = uuid.MustParse("11111111-1111-1111-1111-111111111111")
	defaultDevelopmentListenerID = uuid.MustParse("22222222-2222-2222-2222-222222222222")
	defaultDevelopmentPoolID     = uuid.MustParse("33333333-3333-3333-3333-333333333333")
)

// DevelopmentOptions configures the local fake-backed smtp-submission listener.
// The listener still executes the real SMTP session, auth, routing, and task
// assembly logic, but resolves auth, domains, and the routing script from in-memory
// fixtures instead of the control-plane database.
type DevelopmentOptions struct {
	Addr                   string
	Domain                 string
	OutputDir              string
	Username               string
	Password               string
	StreamType             string
	VerifiedSendingDomains []string
}

// DefaultDevelopmentOptions returns the stable fake fixture values used by the
// local development listener.
func DefaultDevelopmentOptions() DevelopmentOptions {
	return DevelopmentOptions{
		Addr:                   DefaultDevelopmentAddr,
		Domain:                 DefaultDevelopmentDomain,
		OutputDir:              DefaultDevelopmentOutputDir,
		Username:               DefaultDevelopmentUsername,
		Password:               DefaultDevelopmentPassword,
		StreamType:             DefaultDevelopmentStream,
		VerifiedSendingDomains: []string{"example.test"},
	}
}

// ResolveDevelopmentOptions applies defaults and validates the development
// fixture configuration.
func ResolveDevelopmentOptions(opts DevelopmentOptions) (DevelopmentOptions, error) {
	defaults := DefaultDevelopmentOptions()

	if strings.TrimSpace(opts.Addr) == "" {
		opts.Addr = defaults.Addr
	}
	if strings.TrimSpace(opts.Domain) == "" {
		opts.Domain = defaults.Domain
	}
	if strings.TrimSpace(opts.OutputDir) == "" {
		opts.OutputDir = defaults.OutputDir
	}
	if strings.TrimSpace(opts.Username) == "" {
		opts.Username = defaults.Username
	}
	if strings.TrimSpace(opts.Password) == "" {
		opts.Password = defaults.Password
	}
	if strings.TrimSpace(opts.StreamType) == "" {
		opts.StreamType = defaults.StreamType
	}

	listenerCfg, err := config.ResolveSMTPSubmission(config.SMTPSubmission{
		Domain: opts.Domain,
		Addr:   opts.Addr,
	})
	if err != nil {
		return DevelopmentOptions{}, err
	}

	normalizedDomains := make([]string, 0, len(opts.VerifiedSendingDomains))
	seenDomains := make(map[string]struct{}, len(opts.VerifiedSendingDomains))
	for _, domain := range opts.VerifiedSendingDomains {
		normalizedDomain := normalizeSendingDomain(domain)
		if normalizedDomain == "" {
			continue
		}
		if _, exists := seenDomains[normalizedDomain]; exists {
			continue
		}
		seenDomains[normalizedDomain] = struct{}{}
		normalizedDomains = append(normalizedDomains, normalizedDomain)
	}
	if len(normalizedDomains) == 0 {
		normalizedDomains = append(normalizedDomains, defaults.VerifiedSendingDomains...)
	}
	sort.Strings(normalizedDomains)

	opts.Addr = listenerCfg.Addr
	opts.Domain = listenerCfg.Domain
	opts.OutputDir = filepath.Clean(strings.TrimSpace(opts.OutputDir))
	opts.Username = strings.TrimSpace(opts.Username)
	opts.Password = strings.TrimSpace(opts.Password)
	opts.StreamType = strings.TrimSpace(opts.StreamType)
	opts.VerifiedSendingDomains = normalizedDomains

	if opts.Username == "" {
		return DevelopmentOptions{}, fmt.Errorf("smtp submission development username must not be empty")
	}
	if opts.Password == "" {
		return DevelopmentOptions{}, fmt.Errorf("smtp submission development password must not be empty")
	}
	if opts.OutputDir == "." {
		return DevelopmentOptions{}, fmt.Errorf("smtp submission development output directory must not resolve to workspace root")
	}

	return opts, nil
}

// developmentRoutingScript is the development listener's routing script: an
// X-Dev-Route header of "reject" or "drop" exercises those terminals, and
// everything else is delivered through the development dedicated pool.
const developmentRoutingScript = `local deps = { pool = { "dev-route-pool" } }

function handle(mail, corbie)
  local route = mail.headers:get("x-dev-route")
  if route == "reject" then
    return corbie.reject{ code = 554, enhanced = "5.7.1", text = "development reject rule triggered", reason = "x-dev-route reject" }
  end
  if route == "drop" then
    return corbie.drop{ reason = "x-dev-route drop" }
  end
  return corbie.deliver:dedicated{ pool = "dev-route-pool" }
end
`

// developmentRoutingPools maps the development script's pool ref to its pool.
func developmentRoutingPools() map[string]string {
	return map[string]string{"dev-route-pool": defaultDevelopmentPoolID.String()}
}

type developmentQueryStore struct {
	listener    db.Listener
	credentials []db.ListenerCredential
	domains     map[string]db.Domain
	pools       []db.IpPool
}

func newDevelopmentQueryStore(opts DevelopmentOptions, passwordHash string) *developmentQueryStore {
	listener := db.Listener{
		ID:           defaultDevelopmentListenerID,
		TenantID:     defaultDevelopmentTenantID,
		ListenerType: listenerType,
		StreamType:   opts.StreamType,
	}

	domains := make(map[string]db.Domain, len(opts.VerifiedSendingDomains))
	for _, domainName := range opts.VerifiedSendingDomains {
		status := verifiedSendingDomainStatus
		domains[domainName] = db.Domain{
			ID:             uuid.New(),
			TenantID:       listener.TenantID,
			DomainName:     domainName,
			Status:         &status,
			SendingEnabled: true,
		}
	}

	return &developmentQueryStore{
		listener: listener,
		credentials: []db.ListenerCredential{{
			ID:         uuid.New(),
			TenantID:   listener.TenantID,
			ListenerID: listener.ID,
			Username:   opts.Username,
			SecretHash: passwordHash,
		}},
		domains: domains,
		pools: []db.IpPool{{
			ID:         defaultDevelopmentPoolID,
			Name:       "dev-route-pool",
			StreamType: opts.StreamType,
			Status:     "active",
		}},
	}
}

// ListListenerCredentialsByUsername lists listener credentials by username, visible to the calling tenant.
func (s *developmentQueryStore) ListListenerCredentialsByUsername(_ context.Context, username string) ([]db.ListenerCredential, error) {
	matches := make([]db.ListenerCredential, 0, 1)
	for _, credential := range s.credentials {
		if credential.Username == username {
			matches = append(matches, credential)
		}
	}
	return matches, nil
}

// GetListener returns the requested listener after verifying tenant ownership.
func (s *developmentQueryStore) GetListener(_ context.Context, id uuid.UUID) (db.Listener, error) {
	if s.listener.ID != id {
		return db.Listener{}, pgx.ErrNoRows
	}
	return s.listener, nil
}

// GetDomainByName returns the requested domain by name after verifying tenant ownership.
func (s *developmentQueryStore) GetDomainByName(_ context.Context, arg db.GetDomainByNameParams) (db.Domain, error) {
	if arg.TenantID != s.listener.TenantID {
		return db.Domain{}, pgx.ErrNoRows
	}
	resolved, ok := s.domains[normalizeSendingDomain(arg.DomainName)]
	if !ok {
		return db.Domain{}, pgx.ErrNoRows
	}
	return resolved, nil
}

// ListSubmissionListenerDomainGrants lists submission listener domain grants visible to the calling tenant.
func (s *developmentQueryStore) ListSubmissionListenerDomainGrants(_ context.Context, listenerID uuid.UUID) ([]db.ListSubmissionListenerDomainGrantsRow, error) {
	if listenerID != s.listener.ID {
		return []db.ListSubmissionListenerDomainGrantsRow{}, nil
	}
	grants := make([]db.ListSubmissionListenerDomainGrantsRow, 0, len(s.domains))
	for _, domain := range s.domains {
		grants = append(grants, db.ListSubmissionListenerDomainGrantsRow{
			TenantID:     s.listener.TenantID,
			ListenerID:   s.listener.ID,
			DomainID:     domain.ID,
			DomainName:   domain.DomainName,
			DomainStatus: domain.Status,
		})
	}
	sort.Slice(grants, func(i, j int) bool {
		return grants[i].DomainName < grants[j].DomainName
	})
	return grants, nil
}

// ListIPPoolsByStreamType lists iP pools by stream type visible to the calling tenant.
// A development pool has no IPs warming, so its effective weight is its weight.
func (s *developmentQueryStore) ListIPPoolsByStreamType(_ context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	pools := make([]db.ListIPPoolsByStreamTypeRow, 0, len(s.pools))
	for _, pool := range s.pools {
		if streamType != "" && pool.StreamType != streamType {
			continue
		}
		pools = append(pools, db.ListIPPoolsByStreamTypeRow{IpPool: pool, EffectiveWeight: float64(pool.Weight)})
	}
	return pools, nil
}

// GetIPPool returns the requested iP pool after verifying tenant ownership.
func (s *developmentQueryStore) GetIPPool(_ context.Context, poolID uuid.UUID) (db.IpPool, error) {
	for _, pool := range s.pools {
		if pool.ID == poolID {
			return pool, nil
		}
	}
	return db.IpPool{}, pgx.ErrNoRows
}

// GetDedicatedIPLease returns the requested dedicated IP lease after verifying tenant ownership.
func (s *developmentQueryStore) GetDedicatedIPLease(_ context.Context, arg db.GetDedicatedIPLeaseParams) (db.DedicatedIpLease, error) {
	if arg.TenantID != s.listener.TenantID {
		return db.DedicatedIpLease{}, pgx.ErrNoRows
	}
	for _, pool := range s.pools {
		if pool.ID == arg.PoolID {
			return db.DedicatedIpLease{TenantID: arg.TenantID, PoolID: arg.PoolID}, nil
		}
	}
	return db.DedicatedIpLease{}, pgx.ErrNoRows
}

// GetTenantSubmissionThrottlePolicy returns the requested tenant submission throttle policy after verifying tenant ownership.
func (s *developmentQueryStore) GetTenantSubmissionThrottlePolicy(_ context.Context, tenantID uuid.UUID) (db.GetTenantSubmissionThrottlePolicyRow, error) {
	if tenantID != s.listener.TenantID {
		return db.GetTenantSubmissionThrottlePolicyRow{}, pgx.ErrNoRows
	}
	return db.GetTenantSubmissionThrottlePolicyRow{
		SubmissionBaseRecipientRatePerMinute: config.DefaultSMTPSubmissionThrottleRecipientRate,
		SubmissionBurst:                      int32(config.DefaultSMTPSubmissionThrottleBurst),
		SubmissionMaxConcurrency:             int32(config.DefaultSMTPSubmissionThrottleMaxConcurrency),
		SubmissionMinRateMultiplier:          config.DefaultSMTPSubmissionThrottleMinRateMultiplier,
		ReputationScore:                      100,
	}, nil
}

// IsTenantOutboundAbusePaused implements the IsTenantOutboundAbusePaused control-plane operation for the calling tenant.
func (s *developmentQueryStore) IsTenantOutboundAbusePaused(context.Context, uuid.UUID) (bool, error) {
	return false, nil
}

// GetTenantHolds implements the GetTenantHolds operation for the calling tenant.
func (s *developmentQueryStore) GetTenantHolds(context.Context, uuid.UUID) (db.GetTenantHoldsRow, error) {
	return db.GetTenantHoldsRow{}, nil
}

type developmentPublishedMessage struct {
	Subject string
	Path    string
	Message proto.Message
}

type developmentSink struct {
	root     string
	mu       sync.Mutex
	sequence int
	tasks    []developmentPublishedMessage
}

func newDevelopmentSink(root string) (*developmentSink, error) {
	if strings.TrimSpace(root) == "" {
		return nil, fmt.Errorf("development output directory must not be empty")
	}
	cleanRoot := filepath.Clean(root)
	if err := os.MkdirAll(filepath.Join(cleanRoot, "tasks"), 0o700); err != nil {
		return nil, fmt.Errorf("create development task directory: %w", err)
	}
	if err := os.MkdirAll(filepath.Join(cleanRoot, "spool"), 0o700); err != nil {
		return nil, fmt.Errorf("create development spool directory: %w", err)
	}
	return &developmentSink{root: cleanRoot}, nil
}

// Publish implements the Publish control-plane operation for the calling tenant.
func (s *developmentSink) Publish(_ context.Context, subject string, msg proto.Message, opts ...messaging.PublishOption) error {
	if msg == nil {
		return fmt.Errorf("development publish message is nil")
	}

	payload, err := protojson.MarshalOptions{Indent: "  ", Multiline: true}.Marshal(msg)
	if err != nil {
		return fmt.Errorf("marshal development publish payload: %w", err)
	}

	s.mu.Lock()
	s.sequence++
	sequence := s.sequence
	s.mu.Unlock()

	filePath := filepath.Join(s.root, "tasks", fmt.Sprintf("%06d_%s.json", sequence, sanitizeDevelopmentFileComponent(subject)))
	encoded, err := json.MarshalIndent(map[string]any{
		"subject": subject,
		"message": json.RawMessage(payload),
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("encode development publish envelope: %w", err)
	}
	encoded = append(encoded, '\n')

	if err := os.WriteFile(filePath, encoded, 0o600); err != nil {
		return fmt.Errorf("write development publish file %q: %w", filePath, err)
	}

	s.mu.Lock()
	s.tasks = append(s.tasks, developmentPublishedMessage{
		Subject: subject,
		Path:    filePath,
		Message: proto.Clone(msg),
	})
	s.mu.Unlock()

	return nil
}

func newDevelopmentTLSConfig(domain string) (*tls.Config, error) {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, fmt.Errorf("generate development tls private key: %w", err)
	}

	now := time.Now().UTC()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(now.UnixNano()),
		Subject:      pkix.Name{CommonName: "localhost"},
		DNSNames: []string{
			"localhost",
			normalizeSendingDomain(domain),
		},
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
		NotBefore:             now.Add(-1 * time.Hour),
		NotAfter:              now.Add(7 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}

	certificateDER, err := x509.CreateCertificate(rand.Reader, template, template, &privateKey.PublicKey, privateKey)
	if err != nil {
		return nil, fmt.Errorf("create development tls certificate: %w", err)
	}

	certificatePEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificateDER})
	privateKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(privateKey)})
	keyPair, err := tls.X509KeyPair(certificatePEM, privateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("load development x509 key pair: %w", err)
	}
	return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{keyPair}}, nil
}

func sanitizeDevelopmentFileComponent(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "output"
	}
	replacer := strings.NewReplacer(
		"/", "_",
		"\\", "_",
		":", "_",
		" ", "_",
		"\t", "_",
	)
	return replacer.Replace(value)
}
