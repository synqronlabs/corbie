// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"path/filepath"
	"testing"

	"uuid"

	"google.golang.org/protobuf/proto"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/credentials"
	"corbie.sh/delivery/relaygrant"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/srs"
	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil/characterize"
	"corbie.sh/testutil/spooltest"
)

// The characterization tests (T16) pin what submission does with real messages: the SMTP replies,
// every published task and ledger event, and the spooled body. They run the real listener, the
// routing sandbox, and the development store; only the bus is a fake. A change to a golden file is
// a change in behavior, made only in a commit that says why (docs/porting/rules.md).

type charCase struct {
	name      string
	sample    string
	script    string // empty applies the listener default
	mailFrom  string
	rcpts     []string
	suspended bool
	paused    bool
	noAuth    bool
}

func TestCharacterizeSubmission(t *testing.T) {
	cases := []charCase{
		{name: "plain-default-shared", sample: "plain"},
		{name: "multipart-alternative-default-shared", sample: "multipart-alternative"},
		{name: "attachment-three-recipients-default-shared", sample: "attachment",
			rcpts: []string{"bob@example.test", "dave@example.test", "erin@elsewhere.example"}},
		{name: "utf8-8bit-default-shared", sample: "utf8-8bit", mailFrom: "<tanaka@sender.example> BODY=8BITMIME"},
		{name: "missing-headers-default-shared", sample: "missing-headers", mailFrom: "<script@sender.example>"},
		{name: "folded-dkim-default-shared", sample: "folded-dkim", mailFrom: "<frank@sender.example>"},
		{name: "plain-dedicated", sample: "plain", script: `local deps = { pool = { "dev-route-pool" } }
function handle(mail, corbie)
  return corbie.deliver:dedicated{ pool = "dev-route-pool" }
end`},
		{name: "plain-reject", sample: "plain", script: `function handle(mail, corbie)
  return corbie.reject{ code = 554, enhanced = "5.7.1", text = "not sent", reason = "test reject" }
end`},
		{name: "plain-drop", sample: "plain", script: `function handle(mail, corbie)
  return corbie.drop{ reason = "test drop" }
end`},
		{name: "plain-header-edit", sample: "plain", script: `function handle(mail, corbie)
  corbie.header:set("X-Route", "characterized")
  return corbie.deliver:shared{}
end`},
		{name: "plain-script-fault", sample: "plain", script: `function handle(mail, corbie)
  error("script bug")
end`},
		{name: "return-path-header", sample: "with-return-path"},
		{name: "unauthenticated", sample: "plain", noAuth: true},
		{name: "unauthorized-sender-domain", sample: "plain", mailFrom: "<someone@unverified.example>"},
		{name: "suspended", sample: "plain", suspended: true},
		{name: "outbound-paused", sample: "plain", paused: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { runSubmissionCharacterization(t, tc) })
	}
}

func runSubmissionCharacterization(t *testing.T, tc charCase) {
	t.Helper()
	opts, err := ResolveDevelopmentOptions(DevelopmentOptions{
		OutputDir: t.TempDir(), VerifiedSendingDomains: []string{"sender.example"},
	})
	if err != nil {
		t.Fatal(err)
	}
	passwordHash, err := credentials.Hash(opts.Password)
	if err != nil {
		t.Fatal(err)
	}
	dev := newDevelopmentQueryStore(opts, passwordHash)
	// The development pool serves both deliveries here; weighted selection needs a weight.
	dev.pools[0].Weight = 1
	store := &charStore{developmentQueryStore: dev, suspended: tc.suspended, paused: tc.paused}
	tlsConfig, err := newDevelopmentTLSConfig(opts.Domain)
	if err != nil {
		t.Fatal(err)
	}
	var router scriptRouter = routingtest.Default{}
	if tc.script != "" {
		router = routingtest.Script(t, listenerType, tc.script, developmentRoutingPools())
	}
	recorder := &characterize.Recorder{}
	stored := &spooltest.Spool{}
	scratchDir := filepath.Join(opts.OutputDir, "scratch")
	svc, err := newService(serviceParts{
		logger:          slog.New(slog.DiscardHandler),
		listenerCfg:     config.SMTPSubmission{Domain: opts.Domain, Addr: opts.Addr},
		tlsConfig:       tlsConfig,
		auth:            newAuthVerifier(store),
		scratch:         scratchSpace{dir: scratchDir},
		rules:           store,
		egressPublisher: newEgressTaskPublisher(recorder, store, charAcceptor(t, store, recorder, stored)),
		scripts:         router,
	})
	if err != nil {
		t.Fatal(err)
	}

	listener := characterize.NewListener(&net.TCPAddr{IP: net.IPv4(203, 0, 113, 7), Port: 50000},
		&net.TCPAddr{IP: net.IPv4(198, 51, 100, 2), Port: 587})
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- svc.server.Serve(ctx, listener) }()

	report := characterize.NewReport(func(key string) ([]byte, error) {
		data, ok := stored.Get(key)
		if !ok {
			return nil, fmt.Errorf("no stored copy %q", key)
		}
		return data, nil
	})
	report.Redact(opts.OutputDir, "<output>")
	report.Normalize(`with ESMTPS?A? id ([0-9a-f]+)`, "<received-id>")
	report.Normalize(`"(?:accepted|submitted)_eml_sha256": "([^"]+)"`, "<sha256 of the accepted message, which includes the Received header>")
	report.Normalize(`"sha256": "([^"]+)"`, "<sha256 of the stored copy, which includes the Received header>")
	report.Normalize(`\bb=((?:[A-Za-z0-9+/=]|\n[ \t]+)+)`, "<signature>")
	report.Normalize(`\bt=(\d+)`, "<signed-at>")
	// A relay task's grant expires at the task's deadline, which follows the time it was accepted.
	report.Normalize(`"grant": "([^"]+)"`, "<grant, which names its expiry>")
	report.Normalize(`"mac": "([^"]+)"`, "<mac over the grant>")
	report.Section("smtp")
	client := characterize.Connect(ctx, t, listener, report)
	client.Cmd("EHLO laptop.sender.example")
	client.StartTLS(opts.Domain)
	client.Cmd("EHLO laptop.sender.example")
	if !tc.noAuth {
		credentials := base64.StdEncoding.EncodeToString([]byte("\x00" + opts.Username + "\x00" + opts.Password))
		client.CmdAs("AUTH PLAIN "+credentials, "AUTH PLAIN <credentials>")
	}
	mailFrom := tc.mailFrom
	if mailFrom == "" {
		mailFrom = "<alice@sender.example>"
	}
	rcpts := tc.rcpts
	if len(rcpts) == 0 {
		rcpts = []string{"bob@example.test"}
	}
	if client.Cmd("MAIL FROM:"+mailFrom) == 250 {
		accepted := 0
		for _, rcpt := range rcpts {
			if client.Cmd("RCPT TO:<"+rcpt+">") == 250 {
				accepted++
			}
		}
		if accepted > 0 {
			client.Data(characterize.Sample(t, tc.sample))
		}
	}
	client.Cmd("QUIT")
	client.Close()

	cancel()
	_ = listener.Close()
	if err := <-served; err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, context.Canceled) {
		t.Logf("serve: %v", err)
	}

	report.Published(t, recorder.Messages(), submissionSpoolRef)
	characterize.Compare(t, "submission-"+tc.name, report)
}

// submissionSpoolRef returns the spool reference a published message carries, if any.
func submissionSpoolRef(msg proto.Message) string {
	if task, ok := msg.(*events.SmtpEgressTask); ok {
		return task.GetPayload().GetSpoolKey()
	}
	return ""
}

// charStore is the development store with the workspace's hold state set by the case.
type charStore struct {
	*developmentQueryStore
	suspended, paused bool
}

// IsTenantSuspended reports the case's access hold.
func (s *charStore) IsTenantSuspended(context.Context, uuid.UUID) (bool, error) {
	return s.suspended, nil
}

// IsTenantOutboundAbusePaused reports the case's outbound hold.
func (s *charStore) IsTenantOutboundAbusePaused(context.Context, uuid.UUID) (bool, error) {
	return s.paused, nil
}

func (s *charStore) ListLeasedIPPoolsForStreamType(context.Context, db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error) {
	return nil, nil
}

func (s *charStore) InsertFeedbackDeliveryRef(context.Context, db.InsertFeedbackDeliveryRefParams) (db.FeedbackDeliveryRef, error) {
	return db.FeedbackDeliveryRef{}, errors.New("characterization: submission issues no feedback tokens here")
}

func (s *charStore) UpsertForwardingSRSRef(context.Context, db.UpsertForwardingSRSRefParams) (db.ForwardingSrsRef, error) {
	return db.ForwardingSrsRef{}, errors.New("characterization: submission forwards nothing")
}

// charAcceptor accepts through the real accept path and signer, into an in-memory spool.
func charAcceptor(t *testing.T, store *charStore, pub *characterize.Recorder, stored *spooltest.Spool) *accept.Acceptor {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	rewriter, err := srs.New("forward.corbie.test", []byte("characterization-srs-secret-0001"))
	if err != nil {
		t.Fatal(err)
	}
	grants, err := relaygrant.NewSigner(relaygrant.Keys{ActiveKID: "g1", Keys: map[string][]byte{"g1": []byte("characterization-grant-secret-01")}})
	if err != nil {
		t.Fatal(err)
	}
	signer, err := accept.NewMailSigner(accept.SignerConfig{
		RelayGrants: grants,
		Store:       store, Keys: charKeys{"s1_private_key": keyPEM}, SRS: rewriter,
		Forwarding: config.SMTPForwarding{
			Domain: "forward.corbie.test",
			ARC:    config.SMTPForwardingARC{Selector: "arc1", AuthServID: "mx.corbie.test", PrivateKey: keyPEM},
			DSN:    config.SMTPForwardingDSN{Selector: "dsn1", PrivateKey: keyPEM},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	acceptor, err := accept.New(mailledger.SourceSMTPSubmission, stored, pub, store, signer, noSuppression{})
	if err != nil {
		t.Fatal(err)
	}
	return acceptor
}

// charKeys is the workspace's DKIM keys, by selector field, for every sending domain.
type charKeys map[string]string

func (k charKeys) GetDKIMPrivateKeys(context.Context, uuid.UUID, uuid.UUID) (map[string]string, error) {
	return k, nil
}
