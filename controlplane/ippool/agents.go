// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// AgentStore is the edge-agent lifecycle's storage. The baseline's queries cover only what the auth
// callout and the IP inventory need; the create, read, credential, and generation queries the
// lifecycle needs are not in it yet, so *db.Queries does not implement this interface today.
type AgentStore interface {
	GetEdgeAgent(ctx context.Context, id uuid.UUID) (db.EdgeAgent, error)
	GetEdgeAgentByEnrollmentTokenHash(ctx context.Context, tokenHash []byte) (db.EdgeAgent, error)
	CreateEnrollingAgent(ctx context.Context, arg db.CreateEnrollingAgentParams) (db.EdgeAgent, error)
	ActivateEdgeAgent(ctx context.Context, arg db.ActivateEdgeAgentParams) (db.EdgeAgent, error)
	SetEdgeAgentCredential(ctx context.Context, arg db.SetEdgeAgentCredentialParams) (db.EdgeAgent, error)
	RevokeEdgeAgent(ctx context.Context, id uuid.UUID) (db.EdgeAgent, error)
	RecordEdgeAgentReport(ctx context.Context, arg db.RecordEdgeAgentReportParams) (db.EdgeAgent, error)
	BumpEdgeAgentGeneration(ctx context.Context, id uuid.UUID) (db.EdgeAgent, error)
	ListEdgeAgentPoolIDs(ctx context.Context, agentID *uuid.UUID) ([]uuid.UUID, error)
	ListIPAddressesByAgent(ctx context.Context, agentID *uuid.UUID) ([]db.IpAddress, error)
	GetIPAddressByAddress(ctx context.Context, ipAddress netip.Addr) (db.IpAddress, error)
	ReportIPAddress(ctx context.Context, arg db.ReportIPAddressParams) (db.IpAddress, error)
	UpdateIPAddressStatus(ctx context.Context, arg db.UpdateIPAddressStatusParams) (db.IpAddress, error)
}

// ConfigPublisher writes and removes the agent configuration entries a Journal owns.
type ConfigPublisher interface {
	PublishAgentConfig(ctx context.Context, agentID uuid.UUID, generation int64) error
	RemoveAgentConfig(ctx context.Context, agentID uuid.UUID) error
}

// CredentialGenerator mints an agent's nkey pair: the seed the agent keeps, and the public key the
// auth callout admits. The default uses nkeys.
type CredentialGenerator interface {
	Generate() (seed, public string, err error)
}

// AgentOptions are what an AgentService is built from. Store, Configs, and Logger are required;
// Credentials and Clock default to nkeys and time.Now.
type AgentOptions struct {
	Store       AgentStore
	Configs     ConfigPublisher
	Credentials CredentialGenerator
	Logger      *slog.Logger
	Clock       func() time.Time
}

// AgentService is the edge-agent lifecycle: single-use enrollment, credential rotation and
// revocation, status, and the reports an agent publishes. It has no API operations yet; the
// contract gap and the queries it needs are in the task report.
type AgentService struct {
	store       AgentStore
	configs     ConfigPublisher
	credentials CredentialGenerator
	logger      *slog.Logger
	now         func() time.Time
}

// NewAgentService checks the dependencies and returns the AgentService.
func NewAgentService(opts AgentOptions) (*AgentService, error) {
	if opts.Store == nil || opts.Configs == nil || opts.Logger == nil {
		return nil, errors.New("ippool: agent store, configuration publisher, and logger are required")
	}
	s := &AgentService{
		store: opts.Store, configs: opts.Configs, credentials: opts.Credentials,
		logger: opts.Logger, now: opts.Clock,
	}
	if s.credentials == nil {
		s.credentials = nkeyCredentials{}
	}
	if s.now == nil {
		s.now = time.Now
	}
	return s, nil
}

// Credential is a newly minted agent credential. Seed is the nkey seed the agent keeps in its data
// directory; it is returned once and never stored or logged.
type Credential struct {
	AgentID uuid.UUID
	Seed    string
}

// Enrollment is a newly issued single-use enrollment token. Token is shown once; only its hash is
// stored.
type Enrollment struct {
	Agent     db.EdgeAgent
	AgentID   uuid.UUID
	Token     string
	ExpiresAt time.Time
}

// enrollmentTokenBytes is the entropy of an enrollment token, and enrollmentTTL how long one lasts.
const (
	enrollmentTokenBytes = 32
	enrollmentTTL        = 24 * time.Hour
)

const constraintAgentName = "edge_agents_name_key"

var agentNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*$`)

// IssueEnrollment creates an enrolling agent and returns its single-use token. The agent's name
// follows the schema's pattern and is unique, so the token names one host.
func (s *AgentService) IssueEnrollment(ctx context.Context, name string) (Enrollment, error) {
	name = strings.TrimSpace(name)
	switch {
	case name == "":
		return Enrollment{}, invalidField("name", "name is required")
	case len(name) > 100:
		return Enrollment{}, invalidField("name", "name must be 100 characters or fewer")
	case !agentNamePattern.MatchString(name):
		return Enrollment{}, invalidField("name", "name must start with a letter or digit and may contain letters, digits, dots, or hyphens")
	}
	token, err := newEnrollmentToken()
	if err != nil {
		return Enrollment{}, err
	}
	hash := sha256.Sum256([]byte(token))
	expires := s.now().Add(enrollmentTTL)
	agent, err := s.store.CreateEnrollingAgent(ctx, db.CreateEnrollingAgentParams{
		Name: name, EnrollmentTokenHash: hash[:],
		EnrollmentExpiresAt: pgtype.Timestamptz{Time: expires.UTC(), Valid: true},
	})
	if uniqueOn(err, constraintAgentName) {
		return Enrollment{}, ErrAgentNameTaken
	}
	if err != nil {
		return Enrollment{}, fmt.Errorf("ippool: create enrolling agent: %w", err)
	}
	return Enrollment{Agent: agent, AgentID: agent.ID, Token: token, ExpiresAt: expires}, nil
}

// newEnrollmentToken draws a random enrollment token.
func newEnrollmentToken() (string, error) {
	raw := make([]byte, enrollmentTokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("ippool: generate enrollment token: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// Enroll exchanges a single-use enrollment token for the agent's own credential. A token that is
// unknown, expired, or already exchanged is refused.
func (s *AgentService) Enroll(ctx context.Context, token string) (Credential, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return Credential{}, ErrEnrollmentInvalid
	}
	hash := sha256.Sum256([]byte(token))
	agent, err := s.store.GetEdgeAgentByEnrollmentTokenHash(ctx, hash[:])
	if errors.Is(err, pgx.ErrNoRows) {
		return Credential{}, ErrEnrollmentInvalid
	}
	if err != nil {
		return Credential{}, fmt.Errorf("ippool: read enrollment: %w", err)
	}
	if agent.Status != agentStatusEnrolling || !agent.EnrollmentExpiresAt.Valid || !s.now().Before(agent.EnrollmentExpiresAt.Time) {
		return Credential{}, ErrEnrollmentInvalid
	}
	seed, public, err := s.credentials.Generate()
	if err != nil {
		return Credential{}, err
	}
	credentialRef := public
	activated, err := s.store.ActivateEdgeAgent(ctx, db.ActivateEdgeAgentParams{ID: agent.ID, CredentialRef: &credentialRef})
	if errors.Is(err, pgx.ErrNoRows) {
		return Credential{}, ErrEnrollmentInvalid
	}
	if err != nil {
		return Credential{}, fmt.Errorf("ippool: activate agent: %w", err)
	}
	s.publish(ctx, activated)
	return Credential{AgentID: activated.ID, Seed: seed}, nil
}

// Rotate replaces an active agent's credential. The old key stops being admitted immediately; a
// connection already admitted lives until its JWT expires.
func (s *AgentService) Rotate(ctx context.Context, agentID uuid.UUID) (Credential, error) {
	agent, err := s.agent(ctx, agentID)
	if err != nil {
		return Credential{}, err
	}
	if agent.Status != agentStatusActive {
		return Credential{}, ErrAgentStateConflict
	}
	seed, public, err := s.credentials.Generate()
	if err != nil {
		return Credential{}, err
	}
	credentialRef := public
	updated, err := s.store.SetEdgeAgentCredential(ctx, db.SetEdgeAgentCredentialParams{ID: agent.ID, CredentialRef: &credentialRef})
	if errors.Is(err, pgx.ErrNoRows) {
		return Credential{}, ErrAgentStateConflict
	}
	if err != nil {
		return Credential{}, fmt.Errorf("ippool: rotate agent credential: %w", err)
	}
	return Credential{AgentID: updated.ID, Seed: seed}, nil
}

// Revoke ends an agent's admission. Its addresses stay in their pools, so an operator drains the
// host first. Revoking a revoked agent succeeds unchanged.
func (s *AgentService) Revoke(ctx context.Context, agentID uuid.UUID) error {
	agent, err := s.agent(ctx, agentID)
	if err != nil {
		return err
	}
	if agent.Status == agentStatusRevoked {
		return nil
	}
	updated, err := s.store.RevokeEdgeAgent(ctx, agent.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAgentStateConflict
	}
	if err != nil {
		return fmt.Errorf("ippool: revoke agent: %w", err)
	}
	if err := s.configs.RemoveAgentConfig(ctx, updated.ID); err != nil {
		s.log(ctx).ErrorContext(ctx, "remove a revoked agent's configuration failed", "agent_id", updated.ID, "err", err)
	}
	return nil
}

// Status returns an agent's stored state.
func (s *AgentService) Status(ctx context.Context, agentID uuid.UUID) (db.EdgeAgent, error) {
	return s.agent(ctx, agentID)
}

// ReportedIP is what an agent observes about one of its addresses.
type ReportedIP struct {
	PublicIP        string
	BindIP          string
	PTRHostname     string
	FCRDNSOK        bool
	FCRDNSCheckedAt time.Time
	// FCRDNSIndeterminate is set when the agent's resolver could not answer its latest check. The
	// address's recorded check and status are then kept: a resolver failure is not a failed check.
	FCRDNSIndeterminate bool
	SentToday           uint64
	SentTodayDate       string
	LastSentAt          time.Time
}

// Report records an agent's version, last-seen time, and addresses, and reconnects it when the set
// of pools its addresses are in changed. An active address whose FCrDNS recheck failed is paused,
// which is the gate a failed recheck enforces; one whose recheck the agent could not complete is
// kept as it is.
type Report struct {
	AgentID   uuid.UUID
	Version   string
	Addresses []ReportedIP
}

// Report records one agent report.
func (s *AgentService) Report(ctx context.Context, report Report) error {
	agent, err := s.agent(ctx, report.AgentID)
	if err != nil {
		return err
	}
	if agent.Status != agentStatusActive {
		return ErrAgentStateConflict
	}
	before, err := s.poolIDs(ctx, agent.ID)
	if err != nil {
		return err
	}
	version := report.Version
	updated, err := s.store.RecordEdgeAgentReport(ctx, db.RecordEdgeAgentReportParams{
		ID: agent.ID, Version: &version, LastSeenAt: pgtype.Timestamptz{Time: s.now().UTC(), Valid: true},
	})
	if err != nil {
		return fmt.Errorf("ippool: record agent report: %w", err)
	}
	if err := s.reportAddresses(ctx, agent.ID, report.Addresses); err != nil {
		return err
	}
	return s.publishAfterReport(ctx, updated, before)
}

// reportAddresses records each reported address and pauses an active one whose check failed. An
// address another agent holds is refused: an IP belongs to exactly one machine. A check the agent
// could not complete keeps the address's recorded check and does not pause it.
func (s *AgentService) reportAddresses(ctx context.Context, agentID uuid.UUID, addresses []ReportedIP) error {
	for _, address := range addresses {
		params, err := reportParams(agentID, address)
		if err != nil {
			return err
		}
		existing, err := s.claim(ctx, agentID, params.IpAddress)
		if err != nil {
			return err
		}
		failed := !address.FCRDNSOK && !address.FCRDNSIndeterminate
		if address.FCRDNSIndeterminate || (failed && !s.pauseFailedRecheck(ctx, existing)) {
			keepRecordedCheck(&params, existing)
		}
		if _, err := s.store.ReportIPAddress(ctx, params); err != nil {
			return fmt.Errorf("ippool: record reported address %s: %w", address.PublicIP, err)
		}
	}
	return nil
}

// keepRecordedCheck replaces a report's FCrDNS result with the one already recorded for the
// address, or with none for an address reported for the first time.
func keepRecordedCheck(params *db.ReportIPAddressParams, existing *db.IpAddress) {
	params.PtrHostname, params.FcrdnsCheckedAt = nil, pgtype.Timestamptz{}
	if existing != nil {
		params.PtrHostname, params.FcrdnsCheckedAt = existing.PtrHostname, existing.FcrdnsCheckedAt
	}
}

// claim refuses an address another agent already holds, and returns the address's recorded row,
// or nil when it has none.
func (s *AgentService) claim(ctx context.Context, agentID uuid.UUID, address netip.Addr) (*db.IpAddress, error) {
	existing, err := s.store.GetIPAddressByAddress(ctx, address)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("ippool: read reported address %s: %w", address, err)
	}
	if existing.AgentID != nil && *existing.AgentID != agentID {
		return nil, ErrAddressClaimed
	}
	return &existing, nil
}

// publishAfterReport bumps the generation when the agent's pools changed, then writes the agent's
// configuration. A projection failure is logged: the report is stored and the next pass retries.
func (s *AgentService) publishAfterReport(ctx context.Context, agent db.EdgeAgent, before []uuid.UUID) error {
	after, err := s.poolIDs(ctx, agent.ID)
	if err != nil {
		return err
	}
	generation := agent.ConfigGeneration
	if !slices.Equal(before, after) {
		bumped, err := s.store.BumpEdgeAgentGeneration(ctx, agent.ID)
		if err != nil {
			return fmt.Errorf("ippool: bump agent generation: %w", err)
		}
		generation = bumped.ConfigGeneration
	}
	if err := s.configs.PublishAgentConfig(ctx, agent.ID, generation); err != nil {
		s.log(ctx).ErrorContext(ctx, "publish edge agent configuration failed", "agent_id", agent.ID, "err", err)
	}
	return nil
}

// pauseFailedRecheck pauses an active address whose PTR no longer resolves back to it, before the
// failed check is recorded: an active address must keep a PTR hostname and a check time, so the
// report could not clear them while it stays active. It reports whether the failed check may be
// recorded. The update can fail, for example when the pool would lose its last active address; that
// is logged for an operator, and the address keeps its recorded check.
func (s *AgentService) pauseFailedRecheck(ctx context.Context, address *db.IpAddress) bool {
	if address == nil || address.Status != addressStatusActive {
		return true
	}
	reason := fcrDNSRecheckPauseReason
	_, err := s.store.UpdateIPAddressStatus(ctx, db.UpdateIPAddressStatusParams{
		Status: addressStatusPaused, PauseReason: &reason, ID: address.ID,
	})
	if err != nil {
		s.log(ctx).ErrorContext(ctx, "pause an address whose FCrDNS recheck failed", "ip_address_id", address.ID, "err", err)
		return false
	}
	return true
}

// ReportConsumerName is the control plane's durable consumer of EDGE_REPORTS.
const ReportConsumerName = "controlplane-reports"

// reportConcurrency is how many agent reports the control plane records at once.
const reportConcurrency = 4

// ReportConsumerConfig returns the configuration of the control plane's report consumer.
func ReportConsumerConfig() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Name:          ReportConsumerName,
		Durable:       ReportConsumerName,
		FilterSubject: bus.EdgeReportsSubjectPrefix + ">",
		DeliverPolicy: jetstream.DeliverNewPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       time.Minute,
		MaxAckPending: bus.AckPendingForConcurrency(reportConcurrency),
		MaxDeliver:    -1,
	}
}

// StartReports consumes EDGE_REPORTS until ctx ends or the returned context is stopped. Agents
// publish on their own subject, so a report is the only thing that carries FCrDNS results, warmup
// counts, and a changed pool set back to the inventory.
func (s *AgentService) StartReports(ctx context.Context, client *bus.Client) (jetstream.ConsumeContext, error) {
	consumer, err := client.StartConsumer(ctx, bus.EdgeReportsStreamName, ReportConsumerConfig(), reportConcurrency, s.logger, s.handleReport)
	if err != nil {
		return nil, fmt.Errorf("ippool: start report consumer: %w", err)
	}
	return consumer, nil
}

// handleReport records one report. A report that does not decode is terminated; a stored report's
// projection failure is logged by Report and does not hold the message.
func (s *AgentService) handleReport(ctx context.Context, msg jetstream.Msg) {
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	var report events.EdgeAgentReport
	if err := proto.Unmarshal(msg.Data(), &report); err != nil {
		logger.ErrorContext(ctx, "decode agent report failed", "subject", msg.Subject(), "err", err)
		_ = bus.Term(ctx, logger, msg)
		return
	}
	agentID, err := uuid.Parse(report.GetAgentId())
	if err != nil || agentID == uuid.Nil() {
		logger.ErrorContext(ctx, "agent report names no agent", "subject", msg.Subject())
		_ = bus.Term(ctx, logger, msg)
		return
	}
	if err := s.Report(ctx, reportFromProto(agentID, &report)); err != nil {
		logger.WarnContext(ctx, "record agent report failed", "agent_id", agentID, "err", err)
		_ = bus.NakWithDelay(ctx, logger, msg, time.Minute)
		return
	}
	_ = bus.Ack(ctx, logger, msg)
}

// reportFromProto types a report the agent published.
func reportFromProto(agentID uuid.UUID, report *events.EdgeAgentReport) Report {
	out := Report{AgentID: agentID, Version: report.GetVersion()}
	for _, ip := range report.GetIps() {
		address := ReportedIP{
			PublicIP: ip.GetPublicIp(), BindIP: ip.GetBindIp(), PTRHostname: ip.GetPtrHostname(),
			FCRDNSOK: ip.GetFcrdnsOk(), FCRDNSIndeterminate: ip.GetFcrdnsIndeterminate(),
			SentToday: ip.GetSentToday(), SentTodayDate: ip.GetSentTodayDate(),
		}
		if checked := ip.GetFcrdnsCheckedAtUnixMs(); checked > 0 {
			address.FCRDNSCheckedAt = time.UnixMilli(checked).UTC()
		}
		if sent := ip.GetLastSentAtUnixMs(); sent > 0 {
			address.LastSentAt = time.UnixMilli(sent).UTC()
		}
		out.Addresses = append(out.Addresses, address)
	}
	return out
}

// reportParams validates one reported address and builds the row it records.
func reportParams(agentID uuid.UUID, in ReportedIP) (db.ReportIPAddressParams, error) {
	public, err := netip.ParseAddr(strings.TrimSpace(in.PublicIP))
	if err != nil {
		return db.ReportIPAddressParams{}, invalidField("public_ip", "public_ip must be a valid IP address")
	}
	params := db.ReportIPAddressParams{
		IpAddress: public, AgentID: &agentID,
		SentToday: int64(in.SentToday), // #nosec G115 -- a daily send count fits in int64
	}
	if strings.TrimSpace(in.BindIP) != "" {
		bind, err := netip.ParseAddr(strings.TrimSpace(in.BindIP))
		if err != nil {
			return db.ReportIPAddressParams{}, invalidField("bind_ip", "bind_ip must be a valid IP address")
		}
		params.BindAddress = &bind
	}
	if ptr := strings.TrimSpace(in.PTRHostname); ptr != "" {
		params.PtrHostname = &ptr
	}
	if in.FCRDNSOK && !in.FCRDNSCheckedAt.IsZero() {
		params.FcrdnsCheckedAt = pgtype.Timestamptz{Time: in.FCRDNSCheckedAt.UTC(), Valid: true}
	}
	if !in.LastSentAt.IsZero() {
		params.LastSentAt = pgtype.Timestamptz{Time: in.LastSentAt.UTC(), Valid: true}
	}
	if in.SentTodayDate != "" {
		day, err := time.Parse(time.DateOnly, in.SentTodayDate)
		if err != nil {
			return db.ReportIPAddressParams{}, invalidField("sent_today_date", "sent_today_date must be a date")
		}
		params.SentTodayDate = pgtype.Date{Time: day, Valid: true}
	}
	return params, nil
}

func (s *AgentService) agent(ctx context.Context, id uuid.UUID) (db.EdgeAgent, error) {
	if id == uuid.Nil() {
		return db.EdgeAgent{}, ErrAgentNotFound
	}
	agent, err := s.store.GetEdgeAgent(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.EdgeAgent{}, ErrAgentNotFound
	}
	if err != nil {
		return db.EdgeAgent{}, fmt.Errorf("ippool: read agent: %w", err)
	}
	return agent, nil
}

func (s *AgentService) poolIDs(ctx context.Context, agentID uuid.UUID) ([]uuid.UUID, error) {
	pools, err := s.store.ListEdgeAgentPoolIDs(ctx, &agentID)
	if err != nil {
		return nil, fmt.Errorf("ippool: read agent pools: %w", err)
	}
	return pools, nil
}

func (s *AgentService) publish(ctx context.Context, agent db.EdgeAgent) {
	if err := s.configs.PublishAgentConfig(ctx, agent.ID, agent.ConfigGeneration); err != nil {
		s.log(ctx).ErrorContext(ctx, "publish a newly enrolled agent's configuration failed", "agent_id", agent.ID, "err", err)
	}
}

func (s *AgentService) log(ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(s.logger, ctx)
}

// nkeyCredentials mints the user nkey pair an agent authenticates with.
type nkeyCredentials struct{}

func (nkeyCredentials) Generate() (string, string, error) {
	pair, err := nkeys.CreateUser()
	if err != nil {
		return "", "", fmt.Errorf("ippool: create agent nkey: %w", err)
	}
	defer pair.Wipe()
	seed, err := pair.Seed()
	if err != nil {
		return "", "", fmt.Errorf("ippool: read agent nkey seed: %w", err)
	}
	public, err := pair.PublicKey()
	if err != nil {
		return "", "", fmt.Errorf("ippool: read agent nkey public key: %w", err)
	}
	return string(seed), public, nil
}
