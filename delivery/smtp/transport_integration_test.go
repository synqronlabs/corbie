// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package smtp

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ravenclient "github.com/synqronlabs/raven/client"
	ravenmail "github.com/synqronlabs/raven/mail"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	controlplane "corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

func TestIntegrationRavenTransportDirectMXSuccessAndConnectionReuse(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"SIZE 10485760", "8BITMIME"},
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	first := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})
	second := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	require.Equal(t, DeliveryStatusDelivered, first.Status)
	require.Equal(t, DeliveryStatusDelivered, second.Status)
	assert.False(t, first.TLS, "the fixture advertises no STARTTLS")
	assert.False(t, second.TLS)
	assert.Equal(t, 1, server.connectionCount())
	assert.Equal(t, 2, server.dataCount())
}

func TestIntegrationRavenTransportClassifiesTransientAndPermanentSMTPFailures(t *testing.T) {
	tests := []struct {
		name         string
		mailReply    string
		wantStatus   DeliveryStatus
		wantCode     int
		wantEnhanced string
	}{
		{
			name:         "transient",
			mailReply:    "451 4.7.0 try again later\r\n",
			wantStatus:   DeliveryStatusDeferred,
			wantCode:     451,
			wantEnhanced: "4.7.0",
		},
		{
			name:         "permanent",
			mailReply:    "550 5.7.1 policy rejection\r\n",
			wantStatus:   DeliveryStatusFailed,
			wantCode:     550,
			wantEnhanced: "5.7.1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := newSMTPFixture(t, smtpFixtureOptions{
				extensions: []string{"SIZE 10485760", "8BITMIME"},
				mailReply:  tt.mailReply,
			})
			defer server.Close()
			transport := newFixtureTransport(server)
			defer func() { _ = transport.Close() }()

			task := integrationTask(t, time.Now().UTC(), integrationEnvelope{})
			envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
			require.NoError(t, err)

			result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

			assert.Equal(t, tt.wantStatus, result.Status)
			assert.Equal(t, tt.wantCode, result.SMTPCode)
			assert.Equal(t, tt.wantEnhanced, result.EnhancedCode)
			assert.Zero(t, server.dataCount())
		})
	}
}

func TestIntegrationRavenTransportSMTPUTF8UnsupportedIsTerminal(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"SIZE 10485760", "8BITMIME"},
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{requiresSMTPUTF8: true})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	assert.Equal(t, DeliveryStatusFailed, result.Status)
	assert.Contains(t, result.Message, "required SMTPUTF8")
	assert.Zero(t, server.mailFromCount())
}

func TestIntegrationRavenTransportSendsDSNAndRemainingDeliverBy(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"SIZE 10485760", "8BITMIME", "DSN", "DELIVERBY 1"},
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	defer func() { _ = transport.Close() }()

	accepted := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
	task := integrationTask(t, accepted, integrationEnvelope{dsn: true, deliveryBy: true})
	envelope, err := RavenEnvelope(task, accepted.Add(2*time.Minute), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	require.Equal(t, DeliveryStatusDelivered, result.Status)
	session := server.singleSession(t)
	require.Len(t, session.mailFrom, 1)
	require.Len(t, session.rcptTo, 1)
	assert.Contains(t, session.mailFrom[0], "RET=FULL")
	assert.Contains(t, session.mailFrom[0], "ENVID=env-1")
	assert.Contains(t, session.mailFrom[0], "BY=480;RT")
	assert.Contains(t, session.rcptTo[0], "NOTIFY=FAILURE,DELAY")
	assert.Contains(t, session.rcptTo[0], "ORCPT=rfc822;old@example.net")
}

func TestIntegrationRavenTransportDeliversToDirectMXWithoutDeliverBy(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"SIZE 10485760", "8BITMIME"},
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	defer func() { _ = transport.Close() }()

	accepted := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
	task := integrationTask(t, accepted, integrationEnvelope{deliveryBy: true})
	envelope, err := RavenEnvelope(task, accepted.Add(2*time.Minute), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	require.Equal(t, DeliveryStatusDelivered, result.Status)
	session := server.singleSession(t)
	require.Len(t, session.mailFrom, 1)
	assert.NotContains(t, session.mailFrom[0], "BY=")
}

func TestIntegrationRavenTransportSmarthostRequiresDeliverBy(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"SIZE 10485760", "8BITMIME", "AUTH PLAIN LOGIN"},
	})
	defer server.Close()
	transport := newSmarthostFixtureTransport(t, server)
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{deliveryBy: true})
	task.DeliveryTarget = &events.SmtpDeliveryTarget{
		Target: &events.SmtpDeliveryTarget_SmarthostRelay{SmarthostRelay: &events.SmarthostRelayDelivery{RelayRef: "relay"}},
	}
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	assert.Equal(t, DeliveryStatusFailed, result.Status)
	assert.Equal(t, ReasonDeliveryByUnsupported, result.Reason, result.Message)
	assert.Zero(t, server.mailFromCount(), "a relay that cannot honor DELIVERBY must not receive the envelope")
}

func TestIntegrationRavenTransportSmarthostSendsDeliverByWhenAdvertised(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"SIZE 10485760", "8BITMIME", "DELIVERBY 1", "AUTH PLAIN LOGIN"},
	})
	defer server.Close()
	transport := newSmarthostFixtureTransport(t, server)
	defer func() { _ = transport.Close() }()

	accepted := time.Now().UTC().Truncate(time.Second).Add(-2 * time.Minute)
	task := integrationTask(t, accepted, integrationEnvelope{deliveryBy: true})
	task.DeliveryTarget = &events.SmtpDeliveryTarget{
		Target: &events.SmtpDeliveryTarget_SmarthostRelay{SmarthostRelay: &events.SmarthostRelayDelivery{RelayRef: "relay"}},
	}
	envelope, err := RavenEnvelope(task, accepted.Add(2*time.Minute), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	require.Equal(t, DeliveryStatusDelivered, result.Status, result.Message)
	session := server.singleSession(t)
	require.Len(t, session.mailFrom, 1)
	assert.Contains(t, session.mailFrom[0], "BY=480;RT")
}

func TestIntegrationRavenTransportDoesNotSendDSNToPeerWithoutDSN(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"SIZE 10485760", "8BITMIME"},
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{dsn: true})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	require.Equal(t, DeliveryStatusDelivered, result.Status)
	session := server.singleSession(t)
	require.Len(t, session.mailFrom, 1)
	require.Len(t, session.rcptTo, 1)
	assert.NotContains(t, session.mailFrom[0], "RET=")
	assert.NotContains(t, session.mailFrom[0], "ENVID=")
	assert.NotContains(t, session.rcptTo[0], "NOTIFY=")
	assert.NotContains(t, session.rcptTo[0], "ORCPT=")
}

func TestIntegrationRavenTransportDirectMXBindsSourceIP(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"SIZE 10485760", "8BITMIME"},
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{
		PublicAddress: "192.0.2.10",
		BindAddress:   "127.0.0.1",
	})

	require.Equal(t, DeliveryStatusDelivered, result.Status)
	session := server.singleSession(t)
	host, _, err := net.SplitHostPort(session.remoteAddr)
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", host)
	// staticMXResolver answers 8.8.8.8 for the MX host; the dialer override sends the connection to
	// the fixture. No MTA-STS policy or DANE record applies, so the session is opportunistic.
	key := directMXPoolKey("192.0.2.10", server.host(), server.port(), []netip.Addr{netip.MustParseAddr("8.8.8.8")}) +
		tlsPoolKey(false, nil)
	_, exists := transport.pools[key]
	assert.True(t, exists, "connection pool must be keyed by the public reputation address")
}

func TestIntegrationRavenTransportRequireTLSSucceedsWithStartTLSAndRequireTLSSupport(t *testing.T) {
	cert, roots := smtpFixtureCertificate(t)
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions:    []string{"STARTTLS"},
		tlsExtensions: []string{"SIZE 10485760", "8BITMIME", "REQUIRETLS"},
		tlsCert:       &cert,
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	transport.cfg.StartTLSOpportunistic = true
	transport.tlsConfig = &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{requireTLS: true})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	require.Equal(t, DeliveryStatusDelivered, result.Status)
	assert.True(t, result.TLS, "the delivered session used TLS")
	session := server.singleSession(t)
	require.Len(t, session.mailFrom, 1)
	assert.True(t, session.tls)
	assert.Contains(t, session.mailFrom[0], "REQUIRETLS")
}

func TestIntegrationRavenTransportRequireTLSWithoutTLSSupportIsTerminal(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"SIZE 10485760", "8BITMIME", "REQUIRETLS"},
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{requireTLS: true})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	assert.Equal(t, DeliveryStatusFailed, result.Status)
	assert.Contains(t, result.Message, "REQUIRETLS requires an active TLS session")
}

// TestIntegrationRavenTransportFallsBackToPlaintextWhenStartTLSHandshakeFails
// pins RFC 7435 opportunistic security in the egress path: a peer that
// advertises STARTTLS but cannot complete the handshake is still deliverable
// over a fresh plaintext connection when the envelope does not require TLS.
func TestIntegrationRavenTransportFallsBackToPlaintextWhenStartTLSHandshakeFails(t *testing.T) {
	serverCert, _ := smtpFixtureCertificate(t)
	_, unrelatedRoots := smtpFixtureCertificate(t)
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"STARTTLS", "SIZE 10485760", "8BITMIME"},
		tlsCert:    &serverCert,
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	transport.cfg.StartTLSOpportunistic = true
	// Roots that do not contain the server certificate make the handshake fail,
	// which is the condition the fallback exists for.
	transport.tlsConfig = &tls.Config{RootCAs: unrelatedRoots, MinVersion: tls.VersionTLS12}
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	require.Equal(t, DeliveryStatusDelivered, result.Status)
	assert.False(t, result.TLS, "the fallback session was plaintext")
	sessions := server.sessionsSnapshot()
	require.Len(t, sessions, 2, "the failed handshake must be retried on a fresh connection")
	assert.Contains(t, sessions[0].commands, "STARTTLS")
	for _, session := range sessions {
		assert.False(t, session.tls, "no session may complete a TLS handshake")
	}
	assert.Equal(t, 1, server.mailFromCount())
}

// TestIntegrationRavenTransportRequireTLSFailsWhenStartTLSHandshakeFails keeps
// the fallback from defeating REQUIRETLS: the envelope must still be refused
// rather than transmitted over the plaintext connection the fallback opened.
func TestIntegrationRavenTransportRequireTLSFailsWhenStartTLSHandshakeFails(t *testing.T) {
	serverCert, _ := smtpFixtureCertificate(t)
	_, unrelatedRoots := smtpFixtureCertificate(t)
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions: []string{"STARTTLS", "SIZE 10485760", "8BITMIME", "REQUIRETLS"},
		tlsCert:    &serverCert,
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	transport.cfg.StartTLSOpportunistic = true
	transport.tlsConfig = &tls.Config{RootCAs: unrelatedRoots, MinVersion: tls.VersionTLS12}
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{requireTLS: true})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	require.Equal(t, DeliveryStatusFailed, result.Status)
	assert.Equal(t, ReasonRequireTLSUnsupported, result.Reason)
	assert.Equal(t, 550, result.SMTPCode)
	assert.Equal(t, "5.7.30", result.EnhancedCode)
	assert.Equal(t, 0, server.mailFromCount(), "REQUIRETLS must not transmit an envelope over plaintext")
}

func TestIntegrationRavenTransportDiscardsConnectionAfterTransactionUncertainty(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions:                 []string{"SIZE 10485760", "8BITMIME"},
		closeFirstDataWithoutReply: true,
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	defer func() { _ = transport.Close() }()

	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	key := poolKey("", server.host(), server.port(), "integration")
	first := transport.send(t.Context(), task, storedMessage(t, task, envelope), dialTarget{key: key, host: server.host(), port: server.port()})
	second := transport.send(t.Context(), task, storedMessage(t, task, envelope), dialTarget{key: key, host: server.host(), port: server.port()})

	assert.Equal(t, DeliveryStatusDeferred, first.Status)
	assert.Equal(t, DeliveryStatusDelivered, second.Status)
	assert.Equal(t, 2, server.connectionCount())
	assert.Equal(t, 2, server.dataCount())
}

func TestIntegrationRavenTransportStreamsLargeMessage(t *testing.T) {
	server := newSMTPFixture(t, smtpFixtureOptions{
		extensions:  []string{"SIZE 4194304", "8BITMIME"},
		discardData: true,
	})
	defer server.Close()
	transport := newFixtureTransport(server)
	defer func() { _ = transport.Close() }()

	body := strings.Repeat("0123456789abcdef0123456789abcdef\r\n", 65536)
	message := []byte("From: sender@example.com\r\nTo: rcpt@example.net\r\nSubject: large\r\n\r\n" + body)
	task := integrationTask(t, time.Now().UTC(), integrationEnvelope{message: message})
	envelope, err := RavenEnvelope(task, time.Now().UTC(), task.GetPayload().GetSizeBytes())
	require.NoError(t, err)

	result := transport.Deliver(t.Context(), task, storedMessage(t, task, envelope), DeliverySource{})

	require.Equal(t, DeliveryStatusDelivered, result.Status)
	session := server.singleSession(t)
	assert.Equal(t, 1, session.dataTransactions)
	assert.GreaterOrEqual(t, session.dataBytes, len(message)-1024)
}

type integrationEnvelope struct {
	requiresSMTPUTF8 bool
	requireTLS       bool
	dsn              bool
	deliveryBy       bool
	message          []byte
}

func integrationTask(t *testing.T, accepted time.Time, opts integrationEnvelope) *events.SmtpEgressTask {
	t.Helper()
	message := []byte("From: sender@example.com\r\nTo: rcpt@example.net\r\nSubject: integration\r\n\r\nbody\r\n")
	if len(opts.message) > 0 {
		message = opts.message
	}
	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, message, 0o600))

	envelope := &events.Envelope{
		MailFrom: "sender@example.com",
		RcptTo:   []*events.Recipient{{Address: "rcpt@example.net"}},
		BodyType: events.BodyType_BODY_TYPE_8BITMIME,
	}
	if opts.requiresSMTPUTF8 {
		envelope.RequiresSmtputf8 = true
	}
	if opts.requireTLS {
		envelope.RequireTls = true
	}
	if opts.dsn {
		envelope.Dsn = &events.DsnParameters{Ret: events.DsnRet_DSN_RET_FULL, Envid: "env-1"}
		envelope.RcptTo[0].DsnNotify = []events.DsnNotify{
			events.DsnNotify_DSN_NOTIFY_FAILURE,
			events.DsnNotify_DSN_NOTIFY_DELAY,
		}
		envelope.RcptTo[0].DsnOrcpt = "rfc822;old@example.net"
	}
	if opts.deliveryBy {
		envelope.DeliveryBy = &events.DeliveryBy{
			Seconds: 600,
			Mode:    events.DeliveryByMode_DELIVERY_BY_MODE_RETURN,
			Trace:   true,
		}
	}

	return &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:        "task-1",
			TenantId:      "11111111-1111-1111-1111-111111111111",
			ListenerId:    "22222222-2222-2222-2222-222222222222",
			AcceptedAtUtc: accepted.Unix(),
		},
		Payload: &events.Payload{
			SpoolKey:  path,
			SizeBytes: int64(len(message)),
			Envelope:  envelope,
		},
		DeliveryTarget: &events.SmtpDeliveryTarget{
			Target: &events.SmtpDeliveryTarget_DirectMx{DirectMx: &events.DirectMxDelivery{}},
		},
		SigningPolicy: events.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH,
	}
}

func newFixtureTransport(server *smtpFixture) *RavenTransport {
	cfg := config.Delivery{
		EHLOHostname:             "corbie.test",
		DirectMXPort:             server.port(),
		ConnectTimeoutSeconds:    5,
		ReadTimeoutSeconds:       5,
		WriteTimeoutSeconds:      5,
		ConnectionPoolSize:       2,
		MaxMessagesPerConnection: 10,
		MaxConnectionIdleSeconds: 60,
		BDATChunkBytes:           65536,
		StartTLSOpportunistic:    false,
		DestinationDefault: config.SMTPEgressThrottle{
			RatePerSecond:  1000,
			Burst:          1000,
			MaxConcurrency: 100,
		},
	}
	transport := NewRavenTransport(cfg, nil)
	transport.resolver = staticMXResolver{host: server.host()}
	transport.newDialer = func(_ string, port int) *ravenclient.Dialer {
		return ravenclient.NewDialer(server.host(), port)
	}
	return transport
}

func newSmarthostFixtureTransport(t *testing.T, server *smtpFixture) *RavenTransport {
	t.Helper()
	transport := newFixtureTransport(server)
	transport.smarthosts = StoredSmarthosts{Queries: fixtureRelayQueries{}, Secrets: fixtureRelaySecrets{host: server.host(), port: server.port()}}
	return transport
}

type fixtureRelayQueries struct{}

func (fixtureRelayQueries) GetSMTPRelayByRef(_ context.Context, arg db.GetSMTPRelayByRefParams) (db.SmtpRelay, error) {
	active := true
	return db.SmtpRelay{
		TenantID:  arg.TenantID,
		RelayRef:  arg.RelayRef,
		VaultPath: "relay/" + arg.RelayRef,
		IsActive:  &active,
	}, nil
}

type fixtureRelaySecrets struct {
	host string
	port int
}

func (s fixtureRelaySecrets) GetSMTPRelay(context.Context, uuid.UUID, string) (controlplane.SMTPRelaySecret, error) {
	return controlplane.SMTPRelaySecret{Host: s.host, Port: s.port, Username: "fixture", Password: "fixture"}, nil
}

type staticMXResolver struct {
	host string
}

func (r staticMXResolver) LookupMX(context.Context, string) ([]*net.MX, error) {
	return []*net.MX{{Host: r.host, Pref: 10}}, nil
}

func (r staticMXResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr("8.8.8.8")}, nil
}

type smtpFixtureOptions struct {
	extensions                 []string
	tlsExtensions              []string
	tlsCert                    *tls.Certificate
	mailReply                  string
	rcptReply                  string
	dataReply                  string
	closeFirstDataWithoutReply bool
	discardData                bool
}

type smtpFixture struct {
	t        *testing.T
	listener net.Listener
	opts     smtpFixtureOptions
	wg       sync.WaitGroup
	mu       sync.Mutex
	sessions []*smtpFixtureSession
}

type smtpFixtureSession struct {
	remoteAddr       string
	tls              bool
	commands         []string
	mailFrom         []string
	rcptTo           []string
	data             [][]string
	dataTransactions int
	dataBytes        int
}

func newSMTPFixture(t *testing.T, opts smtpFixtureOptions) *smtpFixture {
	t.Helper()
	if opts.mailReply == "" {
		opts.mailReply = "250 2.1.0 Ok\r\n"
	}
	if opts.rcptReply == "" {
		opts.rcptReply = "250 2.1.5 Ok\r\n"
	}
	if opts.dataReply == "" {
		opts.dataReply = "250 2.0.0 Ok: queued as TEST123\r\n"
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	fixture := &smtpFixture{t: t, listener: listener, opts: opts}
	fixture.wg.Add(1)
	go fixture.accept()
	return fixture
}

func (s *smtpFixture) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.t.Logf("smtp fixture accept failed: %v", err)
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.handle(conn)
		}()
	}
}

func (s *smtpFixture) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	session := &smtpFixtureSession{remoteAddr: conn.RemoteAddr().String()}
	s.mu.Lock()
	s.sessions = append(s.sessions, session)
	s.mu.Unlock()

	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	writeSMTP(writer, "220 fixture ESMTP\r\n")
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimRight(line, "\r\n")
		upper := strings.ToUpper(line)
		s.record(session, func() {
			session.commands = append(session.commands, line)
		})
		switch {
		case strings.HasPrefix(upper, "EHLO"):
			s.writeEHLO(writer, session.tls)
		case upper == "STARTTLS":
			if s.opts.tlsCert == nil {
				writeSMTP(writer, "454 4.7.0 TLS not available\r\n")
				continue
			}
			writeSMTP(writer, "220 2.0.0 Ready to start TLS\r\n")
			tlsConn := tls.Server(conn, &tls.Config{
				Certificates: []tls.Certificate{*s.opts.tlsCert},
				MinVersion:   tls.VersionTLS12,
			})
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn = tlsConn
			reader = bufio.NewReader(tlsConn)
			writer = bufio.NewWriter(tlsConn)
			s.record(session, func() {
				session.tls = true
			})
		case strings.HasPrefix(upper, "AUTH "):
			writeSMTP(writer, "235 2.7.0 Authentication successful\r\n")
		case upper == "NOOP":
			writeSMTP(writer, "250 2.0.0 Ok\r\n")
		case strings.HasPrefix(upper, "MAIL FROM:"):
			s.record(session, func() {
				session.mailFrom = append(session.mailFrom, line)
			})
			writeSMTP(writer, s.opts.mailReply)
		case strings.HasPrefix(upper, "RCPT TO:"):
			s.record(session, func() {
				session.rcptTo = append(session.rcptTo, line)
			})
			writeSMTP(writer, s.opts.rcptReply)
		case upper == "DATA":
			writeSMTP(writer, "354 End data with <CR><LF>.<CR><LF>\r\n")
			lines := make([]string, 0)
			bytesRead := 0
			for {
				dataLine, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				dataLine = strings.TrimRight(dataLine, "\r\n")
				if dataLine == "." {
					break
				}
				bytesRead += len(dataLine) + 2
				if !s.opts.discardData {
					lines = append(lines, dataLine)
				}
			}
			shouldClose := false
			s.record(session, func() {
				session.dataTransactions++
				session.dataBytes += bytesRead
				if !s.opts.discardData {
					session.data = append(session.data, lines)
				}
				shouldClose = s.opts.closeFirstDataWithoutReply && s.totalDataTransactionsLocked() == 1
			})
			if shouldClose {
				return
			}
			writeSMTP(writer, s.opts.dataReply)
		case upper == "RSET":
			writeSMTP(writer, "250 2.0.0 Ok\r\n")
		case upper == "QUIT":
			writeSMTP(writer, "221 2.0.0 Bye\r\n")
			return
		default:
			writeSMTP(writer, "250 2.0.0 Ok\r\n")
		}
	}
}

func (s *smtpFixture) writeEHLO(writer *bufio.Writer, tlsActive bool) {
	extensions := s.opts.extensions
	if tlsActive && len(s.opts.tlsExtensions) > 0 {
		extensions = s.opts.tlsExtensions
	}
	if len(extensions) == 0 {
		writeSMTP(writer, "250 fixture\r\n")
		return
	}
	writeSMTP(writer, "250-fixture\r\n")
	for i, ext := range extensions {
		prefix := "250-"
		if i == len(extensions)-1 {
			prefix = "250 "
		}
		writeSMTP(writer, prefix+ext+"\r\n")
	}
}

func (s *smtpFixture) totalDataTransactionsLocked() int {
	total := 0
	for _, session := range s.sessions {
		total += session.dataTransactions
	}
	return total
}

func (s *smtpFixture) record(session *smtpFixtureSession, fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn()
}

func (s *smtpFixture) Close() {
	_ = s.listener.Close()
	s.wg.Wait()
}

func (s *smtpFixture) host() string {
	host, _, err := net.SplitHostPort(s.listener.Addr().String())
	if err != nil {
		return "127.0.0.1"
	}
	return host
}

func (s *smtpFixture) port() int {
	_, portText, err := net.SplitHostPort(s.listener.Addr().String())
	if err != nil {
		panic(err)
	}
	var port int
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil {
		panic(err)
	}
	return port
}

func (s *smtpFixture) connectionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

func (s *smtpFixture) dataCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.totalDataTransactionsLocked()
}

func (s *smtpFixture) mailFromCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	total := 0
	for _, session := range s.sessions {
		total += len(session.mailFrom)
	}
	return total
}

func (s *smtpFixture) singleSession(t *testing.T) smtpFixtureSession {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	require.Len(t, s.sessions, 1)
	return *s.sessions[0]
}

func (s *smtpFixture) sessionsSnapshot() []smtpFixtureSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	sessions := make([]smtpFixtureSession, 0, len(s.sessions))
	for _, session := range s.sessions {
		sessions = append(sessions, *session)
	}
	return sessions
}

func writeSMTP(writer *bufio.Writer, value string) {
	_, _ = writer.WriteString(value)
	_ = writer.Flush()
}

func smtpFixtureCertificate(t *testing.T) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	require.NoError(t, err)
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(certPEM))
	return cert, roots
}

// storedMessage opens the task's message file for one delivery, closing it when the test ends.
func storedMessage(t *testing.T, task *events.SmtpEgressTask, envelope ravenmail.Envelope) Message {
	t.Helper()
	body, err := os.Open(task.GetPayload().GetSpoolKey())
	require.NoError(t, err)
	t.Cleanup(func() { _ = body.Close() })
	return Message{Envelope: envelope, Body: body}
}
