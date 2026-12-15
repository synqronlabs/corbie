// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package natsauth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	natsmod "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"corbie.sh/bus"
	"corbie.sh/credentials/argon2id"
	"corbie.sh/natsauth"
	"corbie.sh/service/natscallout"
)

// The client tier's CLIENT_NOTIFY mirror follows the hub across the leafnode with
// exactly the rendered permissions: the tier's bootstrap identity creates the
// mirror, the hub's leafnode user lets the mirror's consumer through, and a
// notification published on the hub reaches the tier.
func TestClientTierMirrorFollowsTheHub(t *testing.T) {
	ctx := t.Context()
	tiers := startTiers(t)
	tierClient := tiers.bootstrap(t)

	subject := bus.ClientNotifyListenerSubject("00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002") + ".accepted"
	_, err := tiers.connect(t, tiers.hubURL, "mta", tiers.credentials.Services["mta"]).JetStream().Publish(ctx, subject, []byte("accepted"))
	require.NoError(t, err)

	require.Eventually(t, func() bool {
		stream, err := tierClient.JetStream().Stream(ctx, bus.ClientNotifyStreamName)
		if err != nil {
			return false
		}
		info, err := stream.Info(ctx)
		return err == nil && info.State.Msgs == 1
	}, 30*time.Second, 500*time.Millisecond, "the tier's mirror never received the hub's notification")
}

// A client reads its listener's notifications end to end with exactly the rendered permissions and
// the callout's grant: the control plane's tier identity creates the listener's consumer on the
// tier's mirror, a notification published on the hub crosses the leafnode, and a client admitted
// by the tier callout pulls and acknowledges it. The hub sweep then clears a consumer an earlier
// version left on the hub, where no client can reach it.
func TestClientReadsNotificationsFromTheTier(t *testing.T) {
	ctx := t.Context()
	tiers := startTiers(t)
	tiers.bootstrap(t)
	tenantID, listenerID := uuid.New(), uuid.New()
	tiers.serveTierCallout(t, tenantID, listenerID)

	tierCP := tiers.connect(t, tiers.tierURL, "nats-control-plane-tier", tiers.credentials.ControlPlaneTier)
	tierConsumers, err := bus.NewNotificationConsumers(tierCP.JetStream())
	require.NoError(t, err)
	require.NoError(t, tierConsumers.EnsureListenerConsumer(ctx, tenantID, listenerID))
	require.NoError(t, tierConsumers.EnsureListenerConsumer(ctx, tenantID, listenerID), "ensuring again is a no-op")

	subject := bus.ClientNotifyListenerSubject(tenantID.String(), listenerID.String()) + ".accepted"
	_, err = tiers.connect(t, tiers.hubURL, "mta", tiers.credentials.Services["mta"]).JetStream().Publish(ctx, subject, []byte("accepted"))
	require.NoError(t, err)

	nc, err := nats.Connect(tiers.tierURL, nats.UserInfo(clientPrefix, clientSecret),
		nats.CustomInboxPrefix("_INBOX."+listenerID.String()))
	require.NoError(t, err, "the tier callout admits the listener credential")
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	consumer, err := js.Consumer(ctx, bus.ClientNotifyStreamName, bus.ClientNotifyDurableName(listenerID.String()))
	require.NoError(t, err, "the client finds its consumer on the tier")
	require.Eventually(t, func() bool {
		batch, err := consumer.Fetch(1, jetstream.FetchMaxWait(time.Second))
		if err != nil {
			return false
		}
		for msg := range batch.Messages() {
			require.Equal(t, "accepted", string(msg.Data()))
			require.NoError(t, msg.Ack(), "the client acknowledges with its granted subject")
			return true
		}
		return false
	}, 30*time.Second, 200*time.Millisecond, "the client never received the hub's notification from the tier")

	require.NoError(t, tierConsumers.EnsureListenerConsumer(ctx, tenantID, listenerID), "a convergence pass")
	require.Eventually(t, func() bool {
		info, err := consumer.Info(ctx)
		return err == nil && info.AckFloor.Stream == 1 && info.NumPending == 0
	}, 10*time.Second, 200*time.Millisecond, "ensuring an existing consumer keeps its acknowledgement floor")
	found, err := tierConsumers.ListenerConsumers(ctx)
	require.NoError(t, err, "the control plane's tier identity lists the consumers it converges")
	require.Equal(t, map[uuid.UUID]bool{listenerID: true}, found, "a consumer the tier stored is current")

	hubCP := tiers.connect(t, tiers.hubURL, "controlplane", tiers.credentials.Services["controlplane"])
	hubConsumers, err := bus.NewNotificationConsumers(hubCP.JetStream())
	require.NoError(t, err)
	require.NoError(t, hubConsumers.EnsureListenerConsumer(ctx, tenantID, listenerID))
	removed, err := hubConsumers.RemoveListenerConsumers(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, removed)
	_, err = hubCP.JetStream().Consumer(ctx, bus.ClientNotifyStreamName, bus.ClientNotifyDurableName(listenerID.String()))
	require.ErrorIs(t, err, jetstream.ErrConsumerNotFound, "the hub keeps no listener consumer")
	_, err = js.Consumer(ctx, bus.ClientNotifyStreamName, bus.ClientNotifyDurableName(listenerID.String()))
	require.NoError(t, err, "the hub sweep leaves the tier's consumer")
}

// The listener credential the fake callout store knows.
const (
	clientPrefix = "cbk_test"
	clientSecret = "test-secret-that-is-long-enough"
)

// tiers is a hub and a client tier joined by a leafnode, each in its own JetStream domain, with
// the configurations natsauth renders.
type tiers struct {
	profile     bus.StreamProfile
	credentials natsauth.Credentials
	issuer      nkeys.KeyPair
	xkey        nkeys.KeyPair
	hubURL      string
	tierURL     string
}

func startTiers(t *testing.T) *tiers {
	t.Helper()
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	credentials, err := natsauth.NewCredentials()
	require.NoError(t, err)
	credentials.HubCallout = "hub-callout"
	credentials.HubIssuerPublic = accountPublicKey(t)
	credentials.HubXKeyPublic = curvePublicKey(t)
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	credentials.IssuerPublic, err = issuer.PublicKey()
	require.NoError(t, err)
	xkey, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	credentials.XKeyPublic, err = xkey.PublicKey()
	require.NoError(t, err)
	placeholder, err := nkeys.CreateUser()
	require.NoError(t, err)
	credentials.HubPlaceholderPublic, err = placeholder.PublicKey()
	require.NoError(t, err)

	caPEM, certPEM, keyPEM := leafnodeCertificates(t, "hub")

	var hub strings.Builder
	hub.WriteString("max_payload: 2097152\n")
	require.NoError(t, natsauth.RenderHub(&hub, profile, credentials))
	hub.WriteString("jetstream { domain: corbie, store_dir: /tmp/js }\n")
	hub.WriteString("leafnodes { port: 7422, tls { cert_file: /certs/hub.crt, key_file: /certs/hub.key } }\n")

	var tier strings.Builder
	tier.WriteString("max_payload: 2097152\n")
	require.NoError(t, natsauth.RenderClient(&tier, credentials, "hub", "/certs/ca.crt"))
	tier.WriteString("jetstream { domain: corbie-client, store_dir: /tmp/js }\n")

	net, err := network.New(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { _ = net.Remove(context.Background()) })

	hubURL := runNATS(t, hub.String(), network.WithNetwork([]string{"hub"}, net), testcontainers.WithFiles(
		testcontainers.ContainerFile{Reader: strings.NewReader(certPEM), ContainerFilePath: "/certs/hub.crt", FileMode: 0o644},
		testcontainers.ContainerFile{Reader: strings.NewReader(keyPEM), ContainerFilePath: "/certs/hub.key", FileMode: 0o644},
	))
	tierURL := runNATS(t, tier.String(), network.WithNetwork([]string{"tier"}, net), testcontainers.WithFiles(
		testcontainers.ContainerFile{Reader: strings.NewReader(caPEM), ContainerFilePath: "/certs/ca.crt", FileMode: 0o644},
	))
	return &tiers{profile: profile, credentials: credentials, issuer: issuer, xkey: xkey, hubURL: hubURL, tierURL: tierURL}
}

func (ts *tiers) connect(t *testing.T, url, user, password string) *bus.Client {
	t.Helper()
	client, err := bus.Connect(bus.ConnectionConfig{URL: url, Environment: "development", Username: user, Password: password,
		InboxPrefix: inboxFor(user)})
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}

// bootstrap creates the hub's CLIENT_NOTIFY and the tier's mirror of it, as the nats job does, and
// returns the tier bootstrap identity's client.
func (ts *tiers) bootstrap(t *testing.T) *bus.Client {
	t.Helper()
	ctx := t.Context()
	require.NoError(t, ts.connect(t, ts.hubURL, "nats", ts.credentials.Services["nats"]).BootstrapStream(ctx, bus.ClientNotifyStreamName))
	mirror, err := bus.ClientNotifyMirrorSpecification(ts.profile, "corbie")
	require.NoError(t, err)
	tierClient := ts.connect(t, ts.tierURL, "nats-bootstrap-tier", ts.credentials.BootstrapTier)
	require.NoError(t, tierClient.BootstrapMirror(ctx, mirror))
	return tierClient
}

// serveTierCallout answers the tier's callout with the production handler, over a store that holds
// one listener credential with notifications enabled.
func (ts *tiers) serveTierCallout(t *testing.T, tenantID, listenerID uuid.UUID) {
	t.Helper()
	hash, err := argon2id.Hash(clientSecret)
	require.NoError(t, err)
	verifier, err := natscallout.NewVerifier(credentialStore{prefix: clientPrefix, candidate: natscallout.CredentialCandidate{
		SecretHash: hash, TenantID: tenantID.String(), ListenerID: listenerID.String(),
		ListenerType: natscallout.ListenerTypeSubmission, NotificationsEnabled: true,
	}}, nil, natscallout.VerifierConfig{CacheTTL: time.Minute, CacheEntries: 16})
	require.NoError(t, err)
	handler, err := natscallout.NewHandler(verifier, ts.issuer, ts.xkey, natscallout.HandlerConfig{JWTLifetime: time.Minute})
	require.NoError(t, err)
	nc, err := nats.Connect(ts.tierURL, nats.UserInfo("nats-auth-callout", ts.credentials.AuthCallout))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	_, err = nc.Subscribe("$SYS.REQ.USER.AUTH", func(msg *nats.Msg) {
		response, err := handler.Handle(context.Background(), msg.Data, msg.Header.Get("Nats-Server-Xkey"))
		if err != nil {
			t.Errorf("callout: %v", err)
			return
		}
		_ = msg.Respond(response)
	})
	require.NoError(t, err)
	require.NoError(t, nc.Flush())
}

// credentialStore is the listener_credentials rows of one prefix.
type credentialStore struct {
	prefix    string
	candidate natscallout.CredentialCandidate
}

func (s credentialStore) ListListenerCredentialsByUsername(_ context.Context, prefix string) ([]natscallout.CredentialCandidate, error) {
	if prefix != s.prefix {
		return nil, nil
	}
	return []natscallout.CredentialCandidate{s.candidate}, nil
}

func runNATS(t *testing.T, config string, options ...testcontainers.ContainerCustomizer) string {
	t.Helper()
	options = append([]testcontainers.ContainerCustomizer{
		natsmod.WithConfigFile(strings.NewReader(config)),
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready").WithStartupTimeout(60 * time.Second)),
	}, options...)
	container, err := natsmod.Run(t.Context(), "nats:2.14.5-alpine", options...)
	require.NoError(t, err)
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	url, err := container.ConnectionString(t.Context())
	require.NoError(t, err)
	return url
}

// inboxFor matches each identity's subscribe grant: hub services use their own
// inbox prefix, the tier's static users the default one.
func inboxFor(user string) string {
	if strings.HasSuffix(user, "-tier") {
		return ""
	}
	return natsauth.InboxPrefix + user
}

func accountPublicKey(t *testing.T) string {
	t.Helper()
	key, err := nkeys.CreateAccount()
	require.NoError(t, err)
	public, err := key.PublicKey()
	require.NoError(t, err)
	return public
}

func curvePublicKey(t *testing.T) string {
	t.Helper()
	key, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	public, err := key.PublicKey()
	require.NoError(t, err)
	return public
}

// leafnodeCertificates returns a CA and a server certificate and key for host, PEM-encoded.
func leafnodeCertificates(t *testing.T, host string) (string, string, string) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	require.NoError(t, err)

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: host}, DNSNames: []string{host},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)

	encode := func(kind string, der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}))
	}
	return encode("CERTIFICATE", caDER), encode("CERTIFICATE", leafDER), encode("EC PRIVATE KEY", keyDER)
}
