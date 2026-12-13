// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"corbie.sh/controlplane/relaycreds"
	"corbie.sh/delivery/relaygrant"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	ravenclient "github.com/synqronlabs/raven/client"
	"google.golang.org/protobuf/proto"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/delivery"
	"corbie.sh/delivery/smtp"
	"corbie.sh/ledger"
	"corbie.sh/mail/srs"
	"corbie.sh/service/outcomes"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil/characterize"
	"corbie.sh/testutil/spooltest"
)

// The characterization tests (T16, carried across T13a's split) pin what a task's delivery sends a
// remote server and what is recorded about it. A case accepts a sample message through the real
// accept path and signer, as mta and submission do; delivers the task it publishes with an edge
// agent's deliverer and the raven transport, against a recording server; and hands the outcome the
// agent publishes to outcomes. The report joins the remote server's transcript, what the agent
// does with the task, and everything published on the way: the task, its ledger events, the
// outcome, and any DSN. The database and the bus are fakes.
//
// They continued the goldens of T13's egress copy, since deleted, for every case, and change only
// where the split changes behavior, each in a commit that says why. Its smarthost cases continue
// here too, since agents deliver relays: the agent fetches the relay's credentials from the
// control plane's broker, which the test runs in process.

var (
	charTenantID   = uuid.MustParse("00000000-0000-4000-8000-00000000a002")
	charListenerID = uuid.MustParse("00000000-0000-4000-8000-00000000b002")
	charPoolID     = uuid.MustParse("00000000-0000-4000-8000-00000000c002")
	charDomainID   = uuid.MustParse("00000000-0000-4000-8000-00000000d002")
	charAgentID    = uuid.MustParse("00000000-0000-4000-8000-00000000e002")
	charPublicIP   = netip.MustParseAddr("192.0.2.10")
	// charAcceptedAt is when every case's message was accepted, and the agent attempts it a minute
	// later. A fixed clock keeps what is derived from the time, such as a DSN's dates and so its
	// digest, the same on every run.
	charAcceptedAt = time.Date(2027, 1, 5, 9, 0, 0, 0, time.UTC)
	charBindIP     = netip.MustParseAddr("127.0.0.1")
)

type charCase struct {
	name       string
	sample     string
	nullSender bool
	rcpts      []string
	signing    events.SmtpSigningPolicy
	bodyType   events.BodyType
	smtputf8   bool
	dsn        bool
	extensions []string
	rcptReply  func(line string) string
	delivered  uint64 // the JetStream delivery count of this attempt
	inbound    bool   // forwarded inbound mail, which earns a local DSN when it fails
	smarthost  bool   // a relay to the workspace's smarthost, the recording server
}

func TestCharacterizeEdge(t *testing.T) {
	reject := func(addr, reply string) func(string) string {
		return func(line string) string {
			if strings.Contains(line, "<"+addr+">") {
				return reply
			}
			return "250 2.1.5 Ok"
		}
	}
	cases := []charCase{
		{name: "plain-direct-dkim", sample: "plain", signing: events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD},
		{name: "multipart-direct-passthrough", sample: "multipart-alternative"},
		{name: "attachment-two-recipients", sample: "attachment", rcpts: []string{"bob@remote.example", "dave@remote.example"},
			signing: events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD},
		{name: "utf8-8bit-to-8bitmime-server", sample: "utf8-8bit", bodyType: events.BodyType_BODY_TYPE_8BITMIME,
			extensions: []string{"8BITMIME"}},
		{name: "utf8-smtputf8-unsupported", sample: "utf8-8bit", bodyType: events.BodyType_BODY_TYPE_8BITMIME, smtputf8: true,
			extensions: []string{"8BITMIME"}},
		{name: "dsn-parameters", sample: "plain", dsn: true, extensions: []string{"DSN"}},
		{name: "rcpt-temporary-failure", sample: "plain", rcptReply: reject("bob@remote.example", "451 4.2.1 mailbox busy")},
		{name: "rcpt-permanent-failure", sample: "plain", rcptReply: reject("bob@remote.example", "550 5.1.1 no such user")},
		{name: "one-of-two-recipients-rejected", sample: "attachment", rcpts: []string{"bob@remote.example", "dave@remote.example"},
			rcptReply: reject("dave@remote.example", "550 5.1.1 no such user")},
		{name: "rcpt-temporary-failure-sixth-attempt", sample: "plain", delivered: 6,
			rcptReply: reject("bob@remote.example", "451 4.2.1 mailbox busy")},
		{name: "inbound-forward-permanent-failure", sample: "plain", inbound: true,
			rcptReply: reject("bob@remote.example", "550 5.1.1 no such user")},
		{name: "inbound-relay-permanent-failure", sample: "plain", inbound: true, smarthost: true,
			extensions: []string{"AUTH PLAIN LOGIN"}, rcptReply: reject("bob@remote.example", "550 5.1.1 no such user")},
		{name: "plain-smarthost", sample: "plain", smarthost: true, extensions: []string{"AUTH PLAIN LOGIN"}},
		{name: "null-sender", sample: "dsn-bounce", nullSender: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runCharacterization(t, tc) })
	}
}

func runCharacterization(t *testing.T, tc charCase) {
	t.Helper()
	mx := characterize.NewMX(t, characterize.MXOptions{
		Extensions: append([]string{"ENHANCEDSTATUSCODES", "PIPELINING"}, tc.extensions...),
		Rcpt:       tc.rcptReply,
	})
	stored := &spooltest.Spool{}
	recorder := &characterize.Recorder{}
	acceptor := charAcceptor(t, stored, recorder, ledger.SourceSMTPSubmission)

	task, subject := acceptCharTask(t, acceptor, recorder, tc)
	msg := &charMsg{data: mustMarshal(t, task), delivered: max(tc.delivered, 1)}
	transport := charTransport(t, mx)
	sender := charSender(t, transport, stored, recorder)
	pool := NewPool(charAcceptedAt, []PoolIP{{Public: charPublicIP, Bind: charBindIP, MaxInFlight: 10}})
	reservation, _, err := pool.Reserve(charAcceptedAt)
	if err != nil || reservation == nil {
		t.Fatalf("reserve the sending IP: %v", err)
	}
	sender.Handle(t.Context(), charPoolID.String(), reservedSource{reservation: reservation, poolID: charPoolID.String(), now: func() time.Time { return charAcceptedAt }}, msg)
	_ = transport.Close()
	mx.Close()
	handleOutcomes(t, charAcceptor(t, stored, recorder, ledger.SourceSMTPEgress), stored, recorder)

	report := characterize.NewReport(func(ref string) ([]byte, error) {
		if data, ok := stored.Get(ref); ok {
			return data, nil
		}
		return nil, os.ErrNotExist
	})
	report.Redact(net.JoinHostPort(mx.Host(), strconv.Itoa(mx.Port())), "<remote-mx>")
	// A signature folds across lines; each line the server received starts with "D: ".
	report.Normalize(`\bb=((?:[A-Za-z0-9+/=]|\n(?:D: )?[ \t]+)+)`, "<signature>")
	report.Normalize(`\bt=(\d+)`, "<signed-at>")
	report.Normalize(`SRS0=([^@]+)@`, "<hash=time=original>")
	// The bytes sent include the signature, so their digest differs on every run.
	report.Normalize(`"rendered_sha256": "([^"]+)"`, "<rendered-sha256>")
	// A long retry delay puts the next attempt past the report's notion of now; the delay itself
	// is in the jetstream section.
	report.Normalize(`"next_attempt_at_unix_ms": "(\d+)"`, "<next-attempt>")
	// A relay task's grant names its expiry, and its MAC covers it.
	report.Normalize(`"grant": "([^"]+)"`, "<grant>")
	report.Normalize(`"mac": "([^"]+)"`, "<mac over the grant>")
	report.Section("task")
	report.Linef("subject: %s", subject)
	report.Linef("delivery count: %d", msg.delivered)
	mx.Record(report)
	report.Section("jetstream")
	for _, action := range msg.actions {
		report.Linef("%s", action)
	}
	report.Published(t, recorder.Messages(), charSpoolRef)
	characterize.Compare(t, "edge-"+tc.name, report)
}

// acceptCharTask accepts the case's sample with its one task, and returns the task as accept
// published it, with its subject.
func acceptCharTask(t *testing.T, acceptor *accept.Acceptor, recorder *characterize.Recorder, tc charCase) (*events.SmtpEgressTask, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "message.eml")
	if err := os.WriteFile(path, characterize.Sample(t, tc.sample), 0o600); err != nil {
		t.Fatal(err)
	}
	task := charTask(tc)
	streamType := "transactional"
	if tc.smarthost {
		streamType = "relay"
	}
	if _, err := acceptor.Accept(t.Context(), accept.Message{
		TenantID: charTenantID, MessageID: uuid.MustParse(task.GetMetadata().GetMessageRef()), AcceptedAt: charAcceptedAt, Path: path,
	}, []*accept.Task{{
		Message:  task,
		Channel:  events.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		Outbound: &accept.Outbound{StreamType: streamType, Recipient: task.GetPayload().GetEnvelope().GetRcptTo()[0].GetAddress()},
		DedupeID: "characterization",
	}}); err != nil {
		t.Fatalf("accept: %v", err)
	}
	for _, published := range recorder.Messages() {
		if accepted, ok := published.Message.(*events.SmtpEgressTask); ok {
			return accepted, published.Subject
		}
	}
	t.Fatal("accept published no task")
	return nil, ""
}

func charTask(tc charCase) *events.SmtpEgressTask {
	rcpts := tc.rcpts
	if len(rcpts) == 0 {
		rcpts = []string{"bob@remote.example"}
	}
	envelope := &events.Envelope{MailFrom: "alice@sender.example", BodyType: tc.bodyType, RequiresSmtputf8: tc.smtputf8}
	if tc.nullSender {
		envelope.MailFrom = ""
	}
	if envelope.GetBodyType() == events.BodyType_BODY_TYPE_UNSPECIFIED {
		envelope.BodyType = events.BodyType_BODY_TYPE_7BIT
	}
	for _, rcpt := range rcpts {
		recipient := &events.Recipient{Address: rcpt}
		if tc.dsn {
			recipient.DsnNotify = []events.DsnNotify{events.DsnNotify_DSN_NOTIFY_FAILURE, events.DsnNotify_DSN_NOTIFY_DELAY}
			recipient.DsnOrcpt = "rfc822;" + rcpt
		}
		envelope.RcptTo = append(envelope.RcptTo, recipient)
	}
	if tc.dsn {
		envelope.Dsn = &events.DsnParameters{Ret: events.DsnRet_DSN_RET_HDRS, Envid: "envid-42"}
	}
	signing := tc.signing
	if signing == events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_UNSPECIFIED {
		signing = events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH
	}
	task := &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:         "00000000-0000-4000-8000-0000000e0001",
			TenantId:       charTenantID.String(),
			ListenerId:     charListenerID.String(),
			AcceptedAtUtc:  charAcceptedAt.Unix(),
			MessageRef:     "00000000-0000-4000-8000-0000000f0001",
			AcceptedTaskId: proto.String("00000000-0000-4000-8000-0000000e0000"),
			MailDirection:  events.MailDirection_MAIL_DIRECTION_OUTBOUND,
			MailStreamType: events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
		},
		Payload:        &events.Payload{Envelope: envelope},
		DeliveryTarget: &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_DirectMx{DirectMx: &events.DirectMxDelivery{}}},
		SigningPolicy:  signing,
	}
	if tc.smarthost {
		task.DeliveryTarget = &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_SmarthostRelay{
			SmarthostRelay: &events.SmarthostRelayDelivery{RelayRef: "relay-primary"}}}
	}
	if tc.inbound && tc.smarthost {
		// What mta publishes for relayed inbound mail whose sender passed SPF.
		charInbound(task, events.TerminalActionType_TERMINAL_ACTION_TYPE_RELAY)
	} else if tc.inbound {
		// What mta publishes for inbound mail forwarded to a remote mailbox, whose sender passed SPF.
		charInbound(task, events.TerminalActionType_TERMINAL_ACTION_TYPE_SMTP_FORWARD)
	}
	return task
}

// charInbound makes task inbound mail whose sender passed SPF, which action sent on.
func charInbound(task *events.SmtpEgressTask, action events.TerminalActionType) {
	task.Metadata.MailDirection = events.MailDirection_MAIL_DIRECTION_INBOUND
	task.Metadata.RoutingDecision = &events.RoutingDecision{TerminalAction: action}
	task.SigningPolicy = events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD
	task.ArcSealContext = &events.ArcSealContext{
		AuthenticationResults: "spf=pass smtp.mailfrom=sender.example; dkim=none; dmarc=pass header.from=sender.example; arc=none",
		ChainValidation:       events.ArcChainValidationStatus_ARC_CHAIN_VALIDATION_STATUS_NONE,
	}
	task.InboundFailureContext = &events.InboundFailureContext{
		OriginalMailFrom: task.GetPayload().GetEnvelope().GetMailFrom(), ExternalDsnAllowed: true,
		Authorization: events.InboundDsnAuthorization_INBOUND_DSN_AUTHORIZATION_SPF_MAILFROM,
		SourceAction:  action,
	}
}

// charGrants signs the grants accept puts in relay tasks, and the broker verifies them.
var charGrants = func() *relaygrant.Signer {
	signer, err := relaygrant.NewSigner(relaygrant.Keys{ActiveKID: "g1", Keys: map[string][]byte{"g1": []byte("characterization-grant-secret-01")}})
	if err != nil {
		panic(err)
	}
	return signer
}()

// charBroker is the control plane's credential broker, answering the agent in process. It
// authorizes the agent for the pool, and the workspace's relay is the recording server.
type charBroker struct {
	broker *relaycreds.Broker
}

func newCharBroker(t *testing.T, mx *characterize.MX) charBroker {
	t.Helper()
	broker, err := relaycreds.New(relaycreds.Options{
		Grants: charGrants, Store: charAuthorizations{},
		Smarthosts: charSmarthosts{host: mx.Host(), port: mx.Port()},
		Logger:     slog.New(slog.DiscardHandler),
		Clock:      func() time.Time { return charAcceptedAt.Add(time.Minute) },
	})
	if err != nil {
		t.Fatal(err)
	}
	return charBroker{broker: broker}
}

func (b charBroker) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	agentID, err := messaging.RelayCredentialsAgent(subject)
	if err != nil {
		return nil, err
	}
	var req events.RelayCredentialRequest
	if err := proto.Unmarshal(data, &req); err != nil {
		return nil, err
	}
	answer, err := proto.Marshal(b.broker.Answer(ctx, agentID, &req))
	return &nats.Msg{Subject: subject, Data: answer}, err
}

// charAuthorizations authorizes only the characterization agent, for its pool and workspace.
type charAuthorizations struct{}

func (charAuthorizations) AuthorizeRelayCredentialFetch(_ context.Context, arg db.AuthorizeRelayCredentialFetchParams) (db.AuthorizeRelayCredentialFetchRow, error) {
	return db.AuthorizeRelayCredentialFetchRow{
		AgentHoldsPool:      arg.AgentID == charAgentID && *arg.PoolID == charPoolID,
		PoolServesWorkspace: arg.TenantID == charTenantID,
	}, nil
}

// charSmarthosts is the workspace's relay, with the egress copy's credentials.
type charSmarthosts struct {
	host string
	port int
}

func (s charSmarthosts) Lookup(_ context.Context, tenantID uuid.UUID, relayRef string) (smtp.Smarthost, error) {
	if tenantID != charTenantID || relayRef != "relay-primary" {
		return smtp.Smarthost{}, pgx.ErrNoRows
	}
	return smtp.Smarthost{Host: s.host, Port: s.port, Username: "relay-user", Password: "relay-password"}, nil
}

// charTransport is the raven transport pointed at the recording server, which is also the
// workspace's smarthost.
func charTransport(t *testing.T, mx *characterize.MX) *smtp.RavenTransport {
	t.Helper()
	cfg := config.Delivery{
		EHLOHostname: "edge.corbie.test", DirectMXPort: mx.Port(),
		ConnectTimeoutSeconds: 5, ReadTimeoutSeconds: 5, WriteTimeoutSeconds: 5,
		ConnectionPoolSize: 1, MaxMessagesPerConnection: 10, MaxConnectionIdleSeconds: 60, BDATChunkBytes: 65536,
		DestinationDefault: config.SMTPEgressThrottle{RatePerSecond: 1000, Burst: 1000, MaxConcurrency: 100},
	}
	return smtp.NewRavenTransport(cfg, NewRelayCredentials(newCharBroker(t, mx), charAgentID)).WithResolver(charResolver{}).
		WithDialer(func(_ string, port int) *ravenclient.Dialer { return ravenclient.NewDialer(mx.Host(), port) })
}

// charRetry is the egress copy's characterization retry policy.
var charRetry = config.SMTPEgressRetry{
	Attempt1MinSeconds: 60, Attempt1MaxSeconds: 60, Attempt2MinSeconds: 300, Attempt2MaxSeconds: 300,
	Attempt3MinSeconds: 900, Attempt3MaxSeconds: 900, Attempt4MinSeconds: 3600, Attempt4MaxSeconds: 3600,
	Attempt5MinSeconds: 14400, Attempt5MaxSeconds: 14400,
}

func charSender(t *testing.T, transport smtp.Transport, stored *spooltest.Spool, recorder *characterize.Recorder) *smtp.Sender {
	t.Helper()
	sender, err := smtp.NewSender(smtp.SenderConfig{
		AgentID: charAgentID.String(), OutcomeSubject: messaging.OutcomeSubject(charAgentID), ScratchDir: t.TempDir(),
		Clock: func() time.Time { return charAcceptedAt.Add(time.Minute) },
	}, smtp.SenderDeps{
		Transport: transport, Retrier: smtp.NewRetrier(delivery.NewRetryPolicy(charRetry)), Holds: NewHolds(),
		Suppression: noSuppression{}, Messages: stored.Reader(), Outcomes: recorder,
	})
	if err != nil {
		t.Fatal(err)
	}
	return sender
}

// acceptNoSuppression finds no suppressed recipients for the accept path.
type acceptNoSuppression struct{}

func (acceptNoSuppression) SuppressedRecipients(context.Context, uuid.UUID, []string) (map[string]accept.Suppression, error) {
	return nil, nil
}

// noSuppression suppresses no recipient.
type noSuppression struct{}

func (noSuppression) Lookup(context.Context, uuid.UUID, string) (events.SuppressionCause, string, uint64, error) {
	return events.SuppressionCause_SUPPRESSION_CAUSE_UNSPECIFIED, "", 0, nil
}

// handleOutcomes hands every outcome the agent published to outcomes, which publishes to the same
// recorder and accepts DSNs as the delivery stage, as it does in production.
func handleOutcomes(t *testing.T, acceptor *accept.Acceptor, stored *spooltest.Spool, recorder *characterize.Recorder) {
	t.Helper()
	returner, err := outcomes.NewDSNReturner(acceptor, stored.Reader(), "fwd.corbie.test", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	svc, err := outcomes.New(outcomes.Options{Ledger: recorder, DSN: returner})
	if err != nil {
		t.Fatal(err)
	}
	for _, published := range recorder.Messages() {
		if outcome, ok := published.Message.(*events.DeliveryOutcome); ok {
			if err := svc.Handle(t.Context(), outcome, nil); err != nil {
				t.Fatalf("outcomes: %v", err)
			}
		}
	}
}

// charSpoolRef returns the spool reference a published message carries, if any.
func charSpoolRef(msg proto.Message) string {
	switch msg := msg.(type) {
	case *events.SmtpEgressTask:
		return msg.GetPayload().GetSpoolKey()
	case *events.DeliveryOutcome:
		return msg.GetPayload().GetSpoolKey()
	}
	return ""
}

// charMsg is the task's JetStream message; it records what the agent does with it.
type charMsg struct {
	jetstream.Msg
	data      []byte
	delivered uint64
	actions   []string
}

func (m *charMsg) Data() []byte { return m.data }
func (m *charMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{NumDelivered: m.delivered}, nil
}
func (m *charMsg) Ack() error { m.actions = append(m.actions, "ack"); return nil }
func (m *charMsg) NakWithDelay(delay time.Duration) error {
	m.actions = append(m.actions, "nak, redeliver in "+delay.String())
	return nil
}
func (m *charMsg) InProgress() error { return nil }

func mustMarshal(t *testing.T, msg proto.Message) []byte {
	t.Helper()
	data, err := proto.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// charAcceptor accepts through the real accept path and signer, into an in-memory spool, as the
// named source service.
func charAcceptor(t *testing.T, stored *spooltest.Spool, recorder *characterize.Recorder, source string) *accept.Acceptor {
	t.Helper()
	keyPEM := charKeyPEM(t)
	rewriter, err := srs.New("fwd.corbie.test", []byte("characterization-srs-secret-0001"))
	if err != nil {
		t.Fatal(err)
	}
	signer, err := accept.NewMailSigner(accept.SignerConfig{
		RelayGrants: charGrants,
		Store:       charStore{}, Keys: charKeys{"corbie1_private_key": keyPEM}, SRS: rewriter,
		Forwarding: config.SMTPForwarding{
			Domain: "fwd.corbie.test",
			ARC:    config.SMTPForwardingARC{Selector: "arc1", AuthServID: "mx.corbie.test", PrivateKey: keyPEM},
			DSN:    config.SMTPForwardingDSN{Selector: "dsn1", PrivateKey: keyPEM},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	acceptor, err := accept.New(source, stored, recorder, charStore{}, signer, acceptNoSuppression{})
	if err != nil {
		t.Fatal(err)
	}
	return acceptor
}

// charStore answers what the accept path asks: the workspace's pools and its sending domain.
type charStore struct{}

func (charStore) ListLeasedIPPoolsForStreamType(context.Context, db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error) {
	return nil, nil
}

func (charStore) ListIPPoolsByStreamType(_ context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	pool := db.IpPool{ID: charPoolID, Name: streamType, StreamType: streamType, Status: "active", Weight: 1}
	return []db.ListIPPoolsByStreamTypeRow{{IpPool: pool, EffectiveWeight: 1}}, nil
}

func (charStore) GetDomainByName(_ context.Context, arg db.GetDomainByNameParams) (db.Domain, error) {
	if arg.DomainName != "sender.example" {
		return db.Domain{}, pgx.ErrNoRows
	}
	selector, status := "corbie1", "verified"
	return db.Domain{ID: charDomainID, TenantID: charTenantID, DomainName: arg.DomainName, DkimActiveSelector: &selector, Status: &status, SendingEnabled: true}, nil
}

func (charStore) InsertFeedbackDeliveryRef(context.Context, db.InsertFeedbackDeliveryRefParams) (db.FeedbackDeliveryRef, error) {
	return db.FeedbackDeliveryRef{}, errors.New("characterization: no feedback tokens")
}

func (charStore) UpsertForwardingSRSRef(_ context.Context, arg db.UpsertForwardingSRSRefParams) (db.ForwardingSrsRef, error) {
	return db.ForwardingSrsRef{TenantID: arg.TenantID}, nil
}

// charKeys is the workspace's DKIM keys, by selector field.
type charKeys map[string]string

func (k charKeys) GetDKIMPrivateKeys(context.Context, uuid.UUID, uuid.UUID) (map[string]string, error) {
	return k, nil
}

// charKeyPEM returns a fresh Ed25519 key. Signatures differ on every run, so the report normalizes
// them; the signed header list and body hash stay.
func charKeyPEM(t *testing.T) string {
	t.Helper()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

// charResolver resolves every domain to one MX with a public address, as the transport requires;
// the test dialer connects to the recording server whatever the address.
type charResolver struct{}

func (charResolver) LookupMX(context.Context, string) ([]*net.MX, error) {
	return []*net.MX{{Host: "mx.remote.example", Pref: 10}}, nil
}

func (charResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
}

var _ messaging.Publisher = (*characterize.Recorder)(nil)
