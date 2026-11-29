package submission

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/apikeys"
	"corbie.sh/config"
	"corbie.sh/routing/runtime/routingtest"
	"corbie.sh/testutil/characterize"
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
function handle(mail, mx)
  return mx.deliver:dedicated{ pool = "dev-route-pool" }
end`},
		{name: "plain-reject", sample: "plain", script: `function handle(mail, mx)
  return mx.reject{ code = 554, enhanced = "5.7.1", text = "not sent", reason = "test reject" }
end`},
		{name: "plain-drop", sample: "plain", script: `function handle(mail, mx)
  return mx.drop{ reason = "test drop" }
end`},
		{name: "plain-header-edit", sample: "plain", script: `function handle(mail, mx)
  mx.header:set("X-Route", "characterized")
  return mx.deliver:shared{}
end`},
		{name: "plain-script-fault", sample: "plain", script: `function handle(mail, mx)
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
	passwordHash, err := apikeys.Hash(opts.Password)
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
	spoolRoot, workRoot := filepath.Join(opts.OutputDir, "spool"), filepath.Join(opts.OutputDir, "work")
	svc, err := newService(slog.New(slog.DiscardHandler), config.SMTPSubmission{Domain: opts.Domain, Addr: opts.Addr},
		tlsConfig, newAuthVerifier(store), spoolRoot, workRoot, store, newEgressTaskPublisher(recorder, store),
		nil, nil, nil, router)
	if err != nil {
		t.Fatal(err)
	}

	listener := characterize.NewListener(&net.TCPAddr{IP: net.IPv4(203, 0, 113, 7), Port: 50000},
		&net.TCPAddr{IP: net.IPv4(198, 51, 100, 2), Port: 587})
	ctx, cancel := context.WithCancel(t.Context())
	served := make(chan error, 1)
	go func() { served <- svc.server.Serve(ctx, listener) }()

	report := characterize.NewReport(os.ReadFile)
	report.Redact(opts.OutputDir, "<output>")
	report.Normalize(`with ESMTPS?A? id ([0-9a-f]+)`, "<received-id>")
	report.Normalize(`"(?:accepted|submitted)_eml_sha256": "([^"]+)"`, "<sha256 of the accepted message, which includes the Received header>")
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
