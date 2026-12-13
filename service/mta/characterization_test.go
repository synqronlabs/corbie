// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"log/slog"
	"math/big"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	ravendns "github.com/synqronlabs/raven/dns"
	"google.golang.org/protobuf/proto"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/delivery/relaygrant"
	mailledger "corbie.sh/ledger"
	"corbie.sh/mail/srs"
	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil/characterize"
	"corbie.sh/testutil/spooltest"
)

// The characterization tests (T16) pin what mta does with real messages: the SMTP replies, every
// published task and ledger event, and the spooled body. They run the real listener and routing
// sandbox; only the database, the bus, and DNS are fakes. A change to a golden file is a change in
// behavior, made only in a commit that says why (docs/porting/rules.md).

var (
	charTenantID   = uuid.MustParse("00000000-0000-4000-8000-00000000a001")
	charListenerID = uuid.MustParse("00000000-0000-4000-8000-00000000b001")
	charPoolID     = uuid.MustParse("00000000-0000-4000-8000-00000000c001")
)

// charClient is the connecting client's address: its SPF record in charDNS passes it.
var charClient = &net.TCPAddr{IP: net.IPv4(192, 0, 2, 25), Port: 40000}

type charCase struct {
	name     string
	sample   string
	script   string // empty applies the listener default
	mailFrom string
	rcpts    []string
	holds    db.GetTenantHoldsRow
	ehlo     string
}

func TestCharacterizeMTA(t *testing.T) {
	relay := `local deps = { relay = { "relay-primary" } }
function handle(mail, corbie)
  return corbie.relay:smtp{ ref = "relay-primary" }
end`
	cases := []charCase{
		{name: "plain-relay", sample: "plain", script: relay},
		{name: "multipart-alternative-relay", sample: "multipart-alternative", script: relay},
		{name: "attachment-two-recipients-relay", sample: "attachment", script: relay,
			rcpts: []string{"bob@example.test", "dave@example.test"}},
		{name: "utf8-8bit-relay", sample: "utf8-8bit", script: relay, mailFrom: "<tanaka@sender.example> BODY=8BITMIME"},
		{name: "dsn-null-sender-relay", sample: "dsn-bounce", script: relay, mailFrom: "<>"},
		{name: "arf-report-relay", sample: "arf-report", script: relay, rcpts: []string{"abuse@example.test"}},
		{name: "missing-headers-relay", sample: "missing-headers", script: relay},
		{name: "folded-dkim-relay", sample: "folded-dkim", script: relay,
			rcpts: []string{"bob@example.test", "second@example.test"}},
		{name: "plain-default-drop", sample: "plain"},
		{name: "plain-reject", sample: "plain", script: `function handle(mail, corbie)
  return corbie.reject{ code = 554, enhanced = "5.7.1", text = "not accepted here", reason = "test reject" }
end`},
		{name: "plain-defer", sample: "plain", script: `function handle(mail, corbie)
  return corbie.defer{ text = "try later" }
end`},
		{name: "plain-header-edit-relay", sample: "plain", script: `local deps = { relay = { "relay-primary" } }
function handle(mail, corbie)
  corbie.header:set("X-Route", "characterized")
  return corbie.relay:smtp{ ref = "relay-primary" }
end`},
		{name: "plain-script-fault", sample: "plain", script: `function handle(mail, corbie)
  error("script bug")
end`},
		{name: "plain-archive-and-relay", sample: "plain", script: `local deps = { storage = { "archive" }, relay = { "relay-primary" } }
function handle(mail, corbie)
  corbie.archive:s3{ ref = "archive", key = "inbound/" .. mail.message.ref .. ".eml" }
  return corbie.relay:smtp{ ref = "relay-primary" }
end`},
		{name: "unknown-domain", sample: "plain", script: relay, rcpts: []string{"someone@unrouted.test"}},
		{name: "access-hold", sample: "plain", script: relay, holds: db.GetTenantHoldsRow{Access: true}},
		{name: "outbound-hold-archive-and-relay", sample: "plain", holds: db.GetTenantHoldsRow{Outbound: true},
			script: `local deps = { storage = { "archive" }, relay = { "relay-primary" } }
function handle(mail, corbie)
  corbie.archive:s3{ ref = "archive", key = "inbound/" .. mail.message.ref .. ".eml" }
  return corbie.relay:smtp{ ref = "relay-primary" }
end`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runMTACharacterization(t, tc)
		})
	}
}

func runMTACharacterization(t *testing.T, tc charCase) {
	t.Helper()
	scratchDir := t.TempDir()
	recorder := &characterize.Recorder{}
	store := &charStore{holds: tc.holds}
	stored := &spooltest.Spool{}
	opts := []serviceOption{
		withAuthenticationVerifier(newAuthenticationVerifier(charDNS{})),
		withAcceptor(charAcceptor(t, store, recorder, stored)),
	}
	if tc.script != "" {
		router := routingtest.Script(t, "mta", tc.script, map[string]string{"shared": charPoolID.String()})
		opts = append(opts, func(o *serviceOptions) { o.scripts = router })
	} else {
		opts = append(opts, func(o *serviceOptions) { o.scripts = routingtest.Default{} })
	}
	svc, err := newService(serviceParts{
		logger:      slog.New(slog.DiscardHandler),
		listenerCfg: config.SMTPMTA{Domain: "mx.corbie.test", Addr: "127.0.0.1:2525"},
		tlsConfig:   charTLSConfig(t),
		scratchDir:  scratchDir,
		routes:      store,
		pub:         recorder,
	}, opts...)
	if err != nil {
		t.Fatal(err)
	}

	listener := characterize.NewListener(charClient, &net.TCPAddr{IP: net.IPv4(198, 51, 100, 1), Port: 25})
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- svc.server.Serve(ctx, listener) }()

	report := characterize.NewReport(func(key string) ([]byte, error) {
		if data, ok := stored.Get(key); ok {
			return data, nil
		}
		return nil, os.ErrNotExist
	})
	report.Redact(scratchDir, "<work>")
	report.Normalize(`with ESMTP id ([0-9a-f]+)`, "<received-id>")
	report.Normalize(`"accepted_eml_sha256": "([^"]+)"`, "<sha256 of the accepted message, which includes the Received header>")
	report.Normalize(`"sha256": "([^"]+)"`, "<sha256 of the stored copy, which includes the Received header>")
	// Signatures, their timestamps, and the SRS hash and timestamp differ on every run.
	report.Normalize(`\bb=((?:[A-Za-z0-9+/=]|\n[ \t]+)+)`, "<signature>")
	report.Normalize(`\bt=(\d+)`, "<signed-at>")
	report.Normalize(`SRS0=([^@]+)@`, "<hash=time=original>")
	// A relay task's grant expires at the task's deadline, which follows the time it was accepted.
	report.Normalize(`"grant": "([^"]+)"`, "<grant, which names its expiry>")
	report.Normalize(`"mac": "([^"]+)"`, "<mac over the grant>")
	report.Section("smtp")
	client := characterize.Connect(ctx, t, listener, report)
	ehlo := tc.ehlo
	if ehlo == "" {
		ehlo = "client.sender.example"
	}
	client.Cmd("EHLO " + ehlo)
	mailFrom := tc.mailFrom
	if mailFrom == "" {
		mailFrom = "<alice@sender.example>"
	}
	client.Cmd("MAIL FROM:" + mailFrom)
	rcpts := tc.rcpts
	if len(rcpts) == 0 {
		rcpts = []string{"bob@example.test"}
	}
	accepted := 0
	for _, rcpt := range rcpts {
		if client.Cmd("RCPT TO:<"+rcpt+">") == 250 {
			accepted++
		}
	}
	if accepted > 0 {
		client.Data(characterize.Sample(t, tc.sample))
	}
	client.Cmd("QUIT")
	client.Close()

	cancel()
	_ = listener.Close()
	if err := <-served; err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, context.Canceled) {
		t.Logf("serve: %v", err)
	}

	report.Published(t, recorder.Messages(), mtaSpoolRef)
	characterize.Compare(t, "mta-"+tc.name, report)
}

// mtaSpoolRef returns the spool reference a published message carries, if any.
func mtaSpoolRef(msg proto.Message) string {
	if task, ok := msg.(*events.SmtpEgressTask); ok {
		return task.GetPayload().GetSpoolKey()
	}
	if task, ok := msg.(*events.S3EgressTask); ok {
		return task.GetPayload().GetSpoolKey()
	}
	return ""
}

// charStore answers the queries the cases reach. Any other query panics on the nil Querier, so a
// case that reaches a new query fails loudly instead of characterizing a zero value.
type charStore struct {
	db.Querier
	holds db.GetTenantHoldsRow
}

func (s *charStore) GetInboundRouteByDomain(_ context.Context, domain string) (db.InboundRoute, error) {
	if domain != "example.test" {
		return db.InboundRoute{}, pgx.ErrNoRows
	}
	verified := true
	return db.InboundRoute{
		ID: uuid.MustParse("00000000-0000-4000-8000-00000000d001"), TenantID: charTenantID, MtaListenerID: charListenerID,
		DomainName: domain, IsVerified: &verified, InboundVerificationStatus: "verified",
	}, nil
}

func (s *charStore) GetListener(_ context.Context, id uuid.UUID) (db.Listener, error) {
	if id != charListenerID {
		return db.Listener{}, pgx.ErrNoRows
	}
	return db.Listener{ID: id, TenantID: charTenantID, ListenerType: "mta", StreamType: "transactional", DisplayName: "Inbound"}, nil
}

func (s *charStore) ListIPPoolsByStreamType(_ context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	pool := db.IpPool{ID: charPoolID, Name: "shared", StreamType: streamType, Status: "active", Weight: 1}
	return []db.ListIPPoolsByStreamTypeRow{{IpPool: pool, EffectiveWeight: 1}}, nil
}

func (s *charStore) GetTenantHolds(context.Context, uuid.UUID) (db.GetTenantHoldsRow, error) {
	return s.holds, nil
}

func (s *charStore) GetTenantOutboundHoldSince(context.Context, uuid.UUID) (db.GetTenantOutboundHoldSinceRow, error) {
	return db.GetTenantOutboundHoldSinceRow{}, pgx.ErrNoRows
}

func (s *charStore) ListActiveWorkspaceOwnerEmails(context.Context, uuid.UUID) ([]db.ListActiveWorkspaceOwnerEmailsRow, error) {
	return nil, nil
}

func (s *charStore) EnqueueSystemMailJob(context.Context, db.EnqueueSystemMailJobParams) (db.SystemMailJob, error) {
	return db.SystemMailJob{}, nil
}

func (s *charStore) GetTenantFeature(context.Context, db.GetTenantFeatureParams) (bool, error) {
	return false, nil
}

func (s *charStore) GetFeedbackDeliveryRefByTokenHash(context.Context, []byte) (db.FeedbackDeliveryRef, error) {
	return db.FeedbackDeliveryRef{}, pgx.ErrNoRows
}

func (s *charStore) GetForwardingSRSRefByTokenHash(context.Context, []byte) (db.ForwardingSrsRef, error) {
	return db.ForwardingSrsRef{}, pgx.ErrNoRows
}

func (s *charStore) UpsertMTARecipientOutcome(context.Context, db.UpsertMTARecipientOutcomeParams) (db.MtaRecipientOutcome, error) {
	return db.MtaRecipientOutcome{}, nil
}

func (s *charStore) ClaimNextGeneratedTaskOutbox(context.Context, db.ClaimNextGeneratedTaskOutboxParams) (db.SmtpGeneratedTaskOutbox, error) {
	return db.SmtpGeneratedTaskOutbox{}, pgx.ErrNoRows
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
		Store:       store, Keys: charKeys{}, SRS: rewriter,
		Forwarding: config.SMTPForwarding{
			Domain: "forward.corbie.test",
			ARC:    config.SMTPForwardingARC{Selector: "arc1", AuthServID: "mx.corbie.test", PrivateKey: keyPEM},
			DSN:    config.SMTPForwardingDSN{Selector: "dsn1", PrivateKey: keyPEM},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	acceptor, err := accept.New(mailledger.SourceSMTPMTA, stored, pub, store, signer, noSuppression{})
	if err != nil {
		t.Fatal(err)
	}
	return acceptor
}

// charKeys has no workspace DKIM keys: no case signs as a workspace.
type charKeys struct{}

func (charKeys) GetDKIMPrivateKeys(context.Context, uuid.UUID, uuid.UUID) (map[string]string, error) {
	return nil, errors.New("characterization: no workspace DKIM keys")
}

func (s *charStore) ListLeasedIPPoolsForStreamType(context.Context, db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error) {
	return nil, nil
}

func (s *charStore) UpsertForwardingSRSRef(context.Context, db.UpsertForwardingSRSRefParams) (db.ForwardingSrsRef, error) {
	return db.ForwardingSrsRef{}, nil
}

// charDNS is the DNS the authentication checks see: sender.example publishes SPF for the client
// and a DMARC policy; nothing else exists.
type charDNS struct{}

func (charDNS) LookupTXT(_ context.Context, name string) (ravendns.Result[string], error) {
	switch strings.TrimSuffix(strings.ToLower(name), ".") {
	case "sender.example":
		return ravendns.Result[string]{Records: []string{"v=spf1 ip4:192.0.2.25 -all"}}, nil
	case "_dmarc.sender.example":
		return ravendns.Result[string]{Records: []string{"v=DMARC1; p=quarantine"}}, nil
	}
	return ravendns.Result[string]{}, ravendns.ErrDNSNotFound
}

func (charDNS) LookupCNAME(context.Context, string) (ravendns.Result[string], error) {
	return ravendns.Result[string]{}, ravendns.ErrDNSNotFound
}

func (charDNS) LookupIP(context.Context, string) (ravendns.Result[net.IP], error) {
	return ravendns.Result[net.IP]{}, ravendns.ErrDNSNotFound
}

func (charDNS) LookupMX(context.Context, string) (ravendns.Result[*net.MX], error) {
	return ravendns.Result[*net.MX]{}, ravendns.ErrDNSNotFound
}

func (charDNS) LookupAddr(context.Context, net.IP) (ravendns.Result[string], error) {
	return ravendns.Result[string]{}, ravendns.ErrDNSNotFound
}

// charTLSConfig is a throwaway self-signed certificate; the cases do not use STARTTLS, but the
// service requires a TLS configuration.
func charTLSConfig(tb testing.TB) *tls.Config {
	tb.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		tb.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "mx.corbie.test"},
		DNSNames: []string{"mx.corbie.test"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		tb.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}
