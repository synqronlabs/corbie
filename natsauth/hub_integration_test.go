// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package natsauth_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	natsmod "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"corbie.sh/bus"
	"corbie.sh/natsauth"
	"corbie.sh/store/spool"
)

func TestGeneratedHubConfigAdmitsEveryServiceAndRefusesTheRest(t *testing.T) {
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	// An added user (extension point 9) is admitted and confined like core's services.
	extra := natsauth.ServiceUser{Name: "worker-x", Publish: []string{"worker.x.events"}}
	credentials, err := natsauth.NewCredentials(extra)
	require.NoError(t, err)
	credentials.HubCallout = "hub-callout"

	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	credentials.HubIssuerPublic, err = issuer.PublicKey()
	require.NoError(t, err)
	xkey, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	credentials.HubXKeyPublic, err = xkey.PublicKey()
	require.NoError(t, err)
	placeholder, err := nkeys.CreateUser()
	require.NoError(t, err)
	credentials.HubPlaceholderPublic, err = placeholder.PublicKey()
	require.NoError(t, err)

	var rendered strings.Builder
	require.NoError(t, natsauth.RenderHub(&rendered, profile, credentials, extra))

	ctx := t.Context()
	container, err := natsmod.Run(ctx, "nats:2.14.5-alpine",
		natsmod.WithConfigFile(strings.NewReader(rendered.String())),
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready").WithStartupTimeout(60*time.Second)),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	url, err := container.ConnectionString(ctx)
	require.NoError(t, err)

	for _, service := range append(natsauth.ServiceNames(), extra.Name) {
		t.Run(service, func(t *testing.T) {
			errors := make(chan error, 4)
			nc, err := nats.Connect(url, nats.UserInfo(service, credentials.Services[service]), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				errors <- err
			}))
			require.NoError(t, err)
			t.Cleanup(nc.Close)

			// Every service may use its own inbox.
			require.NoError(t, nc.Publish(natsauth.InboxPrefix+service+".test", []byte("ok")))
			require.NoError(t, nc.Flush())

			// A representative core subject from the table is allowed too; API-only
			// identities rely on the inbox check above.
			publish, _, ok := natsauth.ServicePermissions(service, profile)
			if service == extra.Name {
				publish, ok = extra.Publish, true
			}
			require.True(t, ok)
			for _, subject := range publish {
				if strings.HasPrefix(subject, "$") {
					continue
				}
				require.NoError(t, nc.Publish(concreteSubject(subject), []byte("ok")))
				require.NoError(t, nc.Flush())
				break
			}

			// A subject outside the table is refused by the server.
			require.NoError(t, nc.Publish("not.allowed."+service, []byte("no")))
			require.NoError(t, nc.Flush())
			select {
			case err := <-errors:
				assert.ErrorIs(t, err, nats.ErrPermissionViolation)
			case <-time.After(2 * time.Second):
				t.Fatal("the server accepted a publish outside the permission table")
			}
		})
	}
}

func TestBootstrapAndSpoolPermissions(t *testing.T) {
	profile, err := bus.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	credentials, err := natsauth.NewCredentials()
	require.NoError(t, err)
	credentials.HubCallout = "hub-callout"
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	credentials.HubIssuerPublic, err = issuer.PublicKey()
	require.NoError(t, err)
	xkey, err := nkeys.CreateCurveKeys()
	require.NoError(t, err)
	credentials.HubXKeyPublic, err = xkey.PublicKey()
	require.NoError(t, err)
	placeholder, err := nkeys.CreateUser()
	require.NoError(t, err)
	credentials.HubPlaceholderPublic, err = placeholder.PublicKey()
	require.NoError(t, err)

	var rendered strings.Builder
	require.NoError(t, natsauth.RenderHub(&rendered, profile, credentials))
	config := "max_payload: 2097152\n" + rendered.String()
	ctx := t.Context()
	container, err := natsmod.Run(ctx, "nats:2.14.5-alpine",
		natsmod.WithConfigFile(strings.NewReader(config)),
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready").WithStartupTimeout(60*time.Second)),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = container.Terminate(context.Background()) })
	url, err := container.ConnectionString(ctx)
	require.NoError(t, err)

	connect := func(service string) *bus.Client {
		client, err := bus.Connect(bus.ConnectionConfig{
			URL: url, Environment: "development",
			InboxPrefix: natsauth.InboxPrefix + service,
			Username:    service, Password: credentials.Services[service],
		})
		require.NoError(t, err)
		t.Cleanup(client.Close)
		return client
	}
	bootstrap := connect("nats")
	require.NoError(t, bootstrap.BootstrapStreams(ctx))
	require.NoError(t, bootstrap.BootstrapBuckets(ctx))
	require.NoError(t, spool.CreateBucket(ctx, bootstrap.JetStream(), spool.BucketConfig{MaxAge: time.Hour, MaxBytes: 64 << 20, Replicas: 1}))

	poolID := uuid.MustParse("00000000-0000-4000-8000-000000000042")
	require.NoError(t, bootstrap.EnsurePoolStream(ctx, poolID))
	writer := connect("mta")
	_, err = writer.JetStream().Publish(ctx, bus.PoolSubject(poolID), []byte("task"))
	require.NoError(t, err)
	read, err := spool.Open(ctx, writer.JetStream())
	require.NoError(t, err)
	_, err = read.Put(ctx, "11111111-1111-1111-1111-111111111111/2026-11-30/22222222-2222-2222-2222-222222222222", strings.NewReader("hello"))
	require.NoError(t, err)

	reader := connect("archive")
	read, err = spool.Open(ctx, reader.JetStream())
	require.NoError(t, err)
	var body strings.Builder
	_, err = read.Get(ctx, "11111111-1111-1111-1111-111111111111/2026-11-30/22222222-2222-2222-2222-222222222222", &body)
	require.NoError(t, err)
	assert.Equal(t, "hello", body.String())

	_, err = read.Put(ctx, "11111111-1111-1111-1111-111111111111/2026-11-30/33333333-3333-3333-3333-333333333333", strings.NewReader("no"))
	assert.Error(t, err, "archive may not write the spool")

	read, err = spool.Open(ctx, writer.JetStream())
	require.NoError(t, err)
	_, err = read.Get(ctx, "11111111-1111-1111-1111-111111111111/2026-11-30/22222222-2222-2222-2222-222222222222", &body)
	assert.Error(t, err, "mta may not read the spool")

	assertConsumer(t, connect("scheduler"), bus.ReconciliationStreamName, "reconcile-dns-verification", "dns.verification.requested")
	assertConsumer(t, connect("archive"), bus.S3EgressStreamName, "s3-egress-test", bus.S3EgressSubject)
	assertConsumer(t, connect("outcomes"), bus.OutcomesStreamName, "outcomes", bus.OutcomesSubjectWildcard)
	assertConsumer(t, connect("feedback"), bus.SMTPFeedbackStreamName, "smtp-feedback", bus.SMTPFeedbackSubject)
	assertConsumer(t, connect("feedback"), bus.SMTPFeedbackStreamName, "smtp-feedback-raw", bus.SMTPFeedbackRawSubject)
	assertConsumer(t, connect("feedback"), bus.MailLedgerStreamName, "smtp-feedback-reputation", bus.MailLedgerSubject)
	assertConsumer(t, connect("ledgerwriter"), bus.MailLedgerStreamName, "ledger-writer", bus.MailLedgerSubject)
	assertConsumer(t, connect("ledgerwriter"), bus.MailLedgerStreamName, "ledger-writer-batch", bus.MailLedgerBatchSubject)
	assertConsumer(t, connect("controlplane"), bus.ClientNotifyStreamName, "notify-test", bus.ClientNotifySubjectWildcard)
}

func concreteSubject(subject string) string {
	subject = strings.ReplaceAll(subject, ">", "test")
	return strings.ReplaceAll(subject, "*", "test")
}

func assertConsumer(t *testing.T, client *bus.Client, stream, name, filter string) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	consumer, err := client.StartConsumer(ctx, stream, jetstream.ConsumerConfig{
		Name: name, Durable: name, FilterSubject: filter,
	}, 1, slog.New(slog.DiscardHandler), func(context.Context, jetstream.Msg) {})
	require.NoError(t, err, "%s on %s", name, stream)
	consumer.Stop()
}
