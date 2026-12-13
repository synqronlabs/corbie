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

	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	natsmod "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"corbie.sh/bus"
	"corbie.sh/natsauth"
)

// The client tier's CLIENT_NOTIFY mirror follows the hub across the leafnode with
// exactly the rendered permissions: the tier's bootstrap identity creates the
// mirror, the hub's leafnode user lets the mirror's consumer through, and a
// notification published on the hub reaches the tier.
func TestClientTierMirrorFollowsTheHub(t *testing.T) {
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	credentials, err := natsauth.NewCredentials()
	require.NoError(t, err)
	credentials.HubCallout = "hub-callout"
	credentials.HubIssuerPublic = accountPublicKey(t)
	credentials.HubXKeyPublic = curvePublicKey(t)
	credentials.IssuerPublic = accountPublicKey(t)
	credentials.XKeyPublic = curvePublicKey(t)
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

	ctx := t.Context()
	net, err := network.New(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = net.Remove(context.Background()) })

	hubURL := runNATS(t, hub.String(), network.WithNetwork([]string{"hub"}, net), testcontainers.WithFiles(
		testcontainers.ContainerFile{Reader: strings.NewReader(certPEM), ContainerFilePath: "/certs/hub.crt", FileMode: 0o644},
		testcontainers.ContainerFile{Reader: strings.NewReader(keyPEM), ContainerFilePath: "/certs/hub.key", FileMode: 0o644},
	))
	tierURL := runNATS(t, tier.String(), network.WithNetwork([]string{"tier"}, net), testcontainers.WithFiles(
		testcontainers.ContainerFile{Reader: strings.NewReader(caPEM), ContainerFilePath: "/certs/ca.crt", FileMode: 0o644},
	))

	connect := func(url, user, password string) *bus.Client {
		client, err := bus.Connect(bus.ConnectionConfig{URL: url, Environment: "development", Username: user, Password: password,
			InboxPrefix: inboxFor(user)})
		require.NoError(t, err)
		t.Cleanup(client.Close)
		return client
	}
	require.NoError(t, connect(hubURL, "nats", credentials.Services["nats"]).BootstrapStream(ctx, bus.ClientNotifyStreamName))

	mirror, err := bus.ClientNotifyMirrorSpecification(profile, "corbie")
	require.NoError(t, err)
	tierClient := connect(tierURL, "nats-bootstrap-tier", credentials.BootstrapTier)
	require.NoError(t, tierClient.BootstrapMirror(ctx, mirror))

	subject := bus.ClientNotifyListenerSubject("00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002") + ".accepted"
	_, err = connect(hubURL, "mta", credentials.Services["mta"]).JetStream().Publish(ctx, subject, []byte("accepted"))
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
