// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package accept_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
	"google.golang.org/protobuf/proto"

	"corbie.sh/accept"
	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/store/spool"
)

type integrationNoSuppression struct{}

func (integrationNoSuppression) SuppressedRecipients(context.Context, uuid.UUID, []string) (map[string]accept.Suppression, error) {
	return nil, nil
}

func TestIntegrationAcceptOverJetStream(t *testing.T) {
	ctx := context.Background()
	client := newBus(t)
	js := client.JetStream()
	require.NoError(t, spool.CreateBucket(ctx, js, spool.BucketConfig{MaxAge: time.Hour, MaxBytes: 64 << 20, Replicas: 1}))
	store, err := spool.Open(ctx, js)
	require.NoError(t, err)
	createStream(t, js, bus.MailLedgerStreamName, bus.MailLedgerSubjectWildcard, 8<<20)

	f := newFixture(t)
	require.NoError(t, client.EnsurePoolStream(ctx, f.pool.ID))
	// The pool's real share of the egress reserve takes too long to fill; a small budget shows the
	// same refusal.
	poolCfg := bus.PoolStreamSpecification(client.StreamProfile(), f.pool.ID)
	small := jetstream.StreamConfig{
		Name: poolCfg.Name, Subjects: poolCfg.Subjects, Retention: poolCfg.Retention, MaxBytes: 64 << 10,
		Discard: poolCfg.Discard, Storage: poolCfg.Storage, Duplicates: poolCfg.DuplicateWindow, MaxMsgSize: poolCfg.MaxMsgSize,
		MaxAge: poolCfg.MaxAge,
	}
	egress, err := js.UpdateStream(ctx, small)
	require.NoError(t, err)
	f.message.Path = writeScratch(t, "Subject: hello\r\n\r\nbody\r\n")
	a, err := accept.New("mta", store, client, f.pools, f.signer, integrationNoSuppression{})
	require.NoError(t, err)

	task := f.outboundTask("r@example.net")
	result, err := a.Accept(ctx, f.message, []*accept.Task{task})
	require.NoError(t, err)

	msg, err := egress.GetLastMsgForSubject(ctx, bus.PoolSubject(f.pool.ID))
	require.NoError(t, err)
	var got corbiev1.SmtpEgressTask
	require.NoError(t, proto.Unmarshal(msg.Data, &got))
	assert.Equal(t, result.Object.Key, got.GetPayload().GetSpoolKey())
	assert.Equal(t, result.Object.SHA256, got.GetPayload().GetSha256())

	var body bytes.Buffer
	_, err = store.Get(ctx, got.GetPayload().GetSpoolKey(), &body)
	require.NoError(t, err)
	assert.Equal(t, "Subject: hello\r\n\r\nbody\r\n", body.String())

	// A retried acceptance of the same message stores each task once.
	_, err = a.Accept(ctx, f.message, []*accept.Task{f.outboundTask("r@example.net")})
	require.NoError(t, err)
	info, err := egress.Info(ctx)
	require.NoError(t, err)
	assert.Equal(t, uint64(1), info.State.Msgs)

	// Once the pool's stream has spent its byte budget, acceptance fails with a temporary error.
	for i := 0; ; i++ {
		require.Less(t, i, 10000, "the stream never filled")
		_, err = a.Accept(ctx, f.message, []*accept.Task{f.outboundTask(fmt.Sprintf("r%d@example.net", i))})
		if err != nil {
			break
		}
	}
	require.ErrorIs(t, err, accept.ErrStreamFull)
}

func createStream(t *testing.T, js jetstream.JetStream, name, subject string, maxBytes int64) jetstream.Stream {
	t.Helper()
	stream, err := js.CreateStream(context.Background(), jetstream.StreamConfig{
		Name: name, Subjects: []string{subject}, MaxBytes: maxBytes, Discard: jetstream.DiscardNew,
		Storage: jetstream.FileStorage, Duplicates: time.Hour,
	})
	require.NoError(t, err)
	return stream
}

func writeScratch(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

// newBus starts NATS with JetStream and returns a bus client for it.
func newBus(t *testing.T) *bus.Client {
	t.Helper()
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		ContainerRequest: testcontainers.ContainerRequest{
			Image:        "nats:2.14.5-alpine",
			Cmd:          []string{"-js"},
			ExposedPorts: []string{"4222/tcp"},
			WaitingFor:   wait.ForLog("Server is ready").WithStartupTimeout(60 * time.Second),
		},
		Started: true,
	})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ctr.Terminate(ctx)) })
	host, err := ctr.Host(ctx)
	require.NoError(t, err)
	port, err := ctr.MappedPort(ctx, "4222/tcp")
	require.NoError(t, err)
	client, err := bus.New(fmt.Sprintf("nats://%s:%s", host, port.Port()), 5*time.Second)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	return client
}
