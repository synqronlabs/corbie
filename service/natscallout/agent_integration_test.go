// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package natscallout

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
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

	messaging "corbie.sh/bus"
	"corbie.sh/natsauth"
	"corbie.sh/store/objectkey"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
)

// The agent permission table of docs/design/delivery.md, proven against a real server: an
// agent connects through the hub callout, every operation the table allows succeeds, and a named
// list of operations it does not allow fails.
func TestAgentPermissionTable(t *testing.T) {
	hub := startHub(t)
	ctx := context.Background()
	mine, theirs := uuid.New(), uuid.New()
	agent, other := newTestAgent(t, "edge-1", mine), newTestAgent(t, "edge-2", theirs)
	hub.serveCallout(t, agent, other)
	hub.seed(t, mine, theirs, agent, other)

	js := agent.connect(t, hub.url)
	hub.answerRelayCredentials(t)

	t.Run("allowed", func(t *testing.T) {
		pool, err := js.Consumer(ctx, messaging.PoolStreamName(mine), messaging.PoolConsumerName)
		require.NoError(t, err, "consumer info on its pool's durable")
		batch, err := pool.Fetch(1, jetstream.FetchMaxWait(5*time.Second))
		require.NoError(t, err, "pull from its pool")
		var fetched int
		for msg := range batch.Messages() {
			require.NoError(t, msg.InProgress(), "in-progress acknowledgement")
			require.NoError(t, msg.Ack(), "acknowledge its pool's task")
			fetched++
		}
		require.NoError(t, batch.Error())
		assert.Equal(t, 1, fetched)

		store, err := spool.Open(ctx, js)
		require.NoError(t, err, "open the spool")
		var body bytes.Buffer
		_, err = store.Get(ctx, hub.objectKey, &body)
		require.NoError(t, err, "read a stored message")
		assert.Equal(t, storedMessage, body.String())

		agents, err := js.KeyValue(ctx, messaging.EdgeAgentsBucket)
		require.NoError(t, err)
		entry, err := agents.Get(ctx, messaging.AgentConfigKey(agent.id))
		require.NoError(t, err, "read its own configuration")
		assert.Equal(t, []byte("config"), entry.Value())
		watchFirst(t, agents, messaging.AgentConfigKey(agent.id), "watch its own configuration")

		holds, err := js.KeyValue(ctx, messaging.EdgeHoldsBucket)
		require.NoError(t, err)
		watchFirst(t, holds, "holds.>", "watch held workspaces")

		suppression, err := js.KeyValue(ctx, messaging.SuppressionBucket)
		require.NoError(t, err)
		_, err = suppression.Get(ctx, messaging.GlobalSuppressionKey("absent"))
		require.ErrorIs(t, err, jetstream.ErrKeyNotFound, "look up a suppression")

		_, err = js.Publish(ctx, messaging.OutcomeSubject(agent.id), []byte("outcome"))
		require.NoError(t, err, "publish an outcome")
		_, err = js.Publish(ctx, messaging.EdgeReportSubject(agent.id), []byte("report"))
		require.NoError(t, err, "publish a report")

		reply, err := js.Conn().Request(messaging.RelayCredentialsSubject(agent.id), []byte("grant"), 5*time.Second)
		require.NoError(t, err, "request relay credentials, and receive the answer in its inbox")
		assert.Equal(t, messaging.RelayCredentialsSubject(agent.id), string(reply.Data))
	})

	denied := []struct {
		name string
		op   func(ctx context.Context) error
	}{
		{"pull another pool's tasks", func(ctx context.Context) error {
			_, err := js.Consumer(ctx, messaging.PoolStreamName(theirs), messaging.PoolConsumerName)
			return err
		}},
		{"create a consumer on its own pool", func(ctx context.Context) error {
			_, err := js.CreateConsumer(ctx, messaging.PoolStreamName(mine), jetstream.ConsumerConfig{Durable: "mine"})
			return err
		}},
		{"create a stream", func(ctx context.Context) error {
			_, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "ROGUE", Subjects: []string{"rogue"}})
			return err
		}},
		{"delete its pool's stream", func(ctx context.Context) error {
			return js.DeleteStream(ctx, messaging.PoolStreamName(mine))
		}},
		{"purge its pool's stream", func(ctx context.Context) error {
			_, err := js.Conn().RequestWithContext(ctx, "$JS.API.STREAM.PURGE."+messaging.PoolStreamName(mine), nil)
			return err
		}},
		{"read another agent's configuration", func(ctx context.Context) error {
			kv, err := js.KeyValue(ctx, messaging.EdgeAgentsBucket)
			if err != nil {
				return err
			}
			_, err = kv.Get(ctx, messaging.AgentConfigKey(other.id))
			return err
		}},
		{"write a hold", func(ctx context.Context) error {
			kv, err := js.KeyValue(ctx, messaging.EdgeHoldsBucket)
			if err != nil {
				return err
			}
			_, err = kv.Put(ctx, messaging.HoldKey(uuid.New()), []byte("held"))
			return err
		}},
		{"write to the spool", func(ctx context.Context) error {
			store, err := spool.Open(ctx, js)
			if err != nil {
				return err
			}
			path := filepath.Join(t.TempDir(), "message.eml")
			if err := os.WriteFile(path, []byte(storedMessage), 0o600); err != nil {
				return err
			}
			_, err = store.PutFile(ctx, objectkey.SpoolKey(uuid.New(), time.Now(), uuid.New()), path)
			return err
		}},
		{"publish another agent's outcome", func(ctx context.Context) error {
			_, err := js.Publish(ctx, messaging.OutcomeSubject(other.id), []byte("outcome"))
			return err
		}},
		{"request relay credentials as another agent", func(ctx context.Context) error {
			_, err := js.Conn().RequestWithContext(ctx, messaging.RelayCredentialsSubject(other.id), []byte("grant"))
			return err
		}},
		{"publish a task", func(ctx context.Context) error {
			_, err := js.Publish(ctx, messaging.PoolSubject(mine), []byte("task"))
			return err
		}},
		{"read the ledger", func(ctx context.Context) error {
			_, err := js.Stream(ctx, messaging.MailLedgerStreamName)
			return err
		}},
	}
	for _, tc := range denied {
		t.Run("denied/"+tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			require.Error(t, tc.op(ctx))
		})
	}

	t.Run("denied/subscribe to another agent's inbox", func(t *testing.T) {
		nc := js.Conn()
		_, err := nc.SubscribeSync(AgentInboxPrefix(other.id) + ".>")
		require.NoError(t, err)
		require.NoError(t, nc.Flush())
		// The server refuses the interest asynchronously; the connection keeps the refusal.
		require.Eventually(t, func() bool {
			last := nc.LastError()
			return last != nil && strings.Contains(last.Error(), AgentInboxPrefix(other.id))
		}, 3*time.Second, 50*time.Millisecond, "subscribing to another agent's inbox was not refused")
	})

	t.Run("an unknown key is refused", func(t *testing.T) {
		stranger := newTestAgent(t, "stranger", mine)
		_, err := nats.Connect(hub.url, nats.Nkey(stranger.publicKey, stranger.key.Sign), nats.Timeout(5*time.Second))
		require.Error(t, err)
	})
}

const storedMessage = "Subject: stored\r\n\r\nbody\r\n"

// hub is a NATS server whose bus account admits agents through the callout.
type hub struct {
	url       string
	issuer    nkeys.KeyPair
	objectKey string
}

func startHub(t *testing.T) *hub {
	t.Helper()
	issuer, err := nkeys.CreateAccount()
	require.NoError(t, err)
	issuerPublic, err := issuer.PublicKey()
	require.NoError(t, err)
	// The server sends clients a nonce to sign only when it has an nkey user configured, and the
	// config file cannot ask for one otherwise. The placeholder's seed is thrown away, so no one can
	// connect as it, and it may do nothing.
	placeholder, err := nkeys.CreateUser()
	require.NoError(t, err)
	placeholderPublic, err := placeholder.PublicKey()
	require.NoError(t, err)
	profile, err := messaging.StreamProfileForEnvironment("development")
	require.NoError(t, err)
	publish, subscribe, ok := natsauth.ServicePermissions("controlplane", profile)
	require.True(t, ok)
	config := fmt.Sprintf(`max_payload: 2097152
jetstream: {}
accounts {
  BUS {
    jetstream: enabled
    users: [
      {user: svc, password: svc},
      {user: controlplane, password: controlplane, permissions: {
        publish: {allow: [%s]},
        subscribe: {allow: [%s]},
      }},
      {user: callout, password: callout},
    ]
  }
  SYS { users: [ {nkey: %s, permissions: {publish: {deny: ">"}, subscribe: {deny: ">"}}} ] }
}
system_account: SYS
authorization {
  auth_callout {
    issuer: %s
    account: BUS
    auth_users: [ callout, controlplane, svc ]
  }
}
`, quotedSubjects(publish), quotedSubjects(subscribe), placeholderPublic, issuerPublic)
	ctx := context.Background()
	ctr, err := natsmod.Run(ctx, "nats:2.14.5-alpine",
		natsmod.WithConfigFile(strings.NewReader(config)),
		testcontainers.WithWaitStrategy(wait.ForLog("Server is ready").WithStartupTimeout(30*time.Second)),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ctr.Terminate(ctx) })
	url, err := ctr.ConnectionString(ctx)
	require.NoError(t, err)
	return &hub{url: url, issuer: issuer}
}

// serveCallout answers the hub's callout with an AgentHandler that knows agents.
func (h *hub) serveCallout(t *testing.T, agents ...*testAgent) {
	t.Helper()
	store := agentStoreFake{}
	for _, agent := range agents {
		store[agent.publicKey] = agent
	}
	handler, err := NewAgentHandler(store, h.issuer, nil, AgentHandlerConfig{Account: "BUS", JWTLifetime: time.Minute})
	require.NoError(t, err)
	nc, err := nats.Connect(h.url, nats.UserInfo("callout", "callout"))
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

// seed creates what a running platform would have: the streams, buckets, and spool, both pools'
// streams with a task in each, a stored message, and each agent's configuration.
// answerRelayCredentials answers every relay credential request with the subject it came on, as
// the control plane would from its queue group.
func (h *hub) answerRelayCredentials(t *testing.T) {
	t.Helper()
	nc, err := nats.Connect(h.url, nats.UserInfo("controlplane", "controlplane"))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	_, err = nc.QueueSubscribe(messaging.RelayCredentialsSubjectWildcard, messaging.RelayCredentialsQueue, func(msg *nats.Msg) {
		_ = msg.Respond([]byte(msg.Subject))
	})
	require.NoError(t, err)
	require.NoError(t, nc.Flush())
}

func quotedSubjects(subjects []string) string {
	quoted := make([]string, len(subjects))
	for i, subject := range subjects {
		quoted[i] = fmt.Sprintf("%q", subject)
	}
	return strings.Join(quoted, ", ")
}

func (h *hub) seed(t *testing.T, mine, theirs uuid.UUID, agents ...*testAgent) {
	t.Helper()
	ctx := context.Background()
	client, err := messaging.New(strings.Replace(h.url, "nats://", "nats://svc:svc@", 1), 10*time.Second)
	require.NoError(t, err)
	t.Cleanup(client.Close)
	js := client.JetStream()
	require.NoError(t, client.BootstrapStreams(ctx))
	require.NoError(t, client.BootstrapBuckets(ctx))
	require.NoError(t, spool.CreateBucket(ctx, js, spool.BucketConfig{MaxAge: time.Hour, MaxBytes: 64 << 20, Replicas: 1}))
	for _, pool := range []uuid.UUID{mine, theirs} {
		require.NoError(t, client.EnsurePoolStream(ctx, pool))
		_, err := js.Publish(ctx, messaging.PoolSubject(pool), []byte("task"))
		require.NoError(t, err)
	}
	store, err := spool.Open(ctx, js)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, []byte(storedMessage), 0o600))
	h.objectKey = objectkey.SpoolKey(uuid.New(), time.Now(), uuid.New())
	_, err = store.PutFile(ctx, h.objectKey, path)
	require.NoError(t, err)
	kv, err := js.KeyValue(ctx, messaging.EdgeAgentsBucket)
	require.NoError(t, err)
	for _, agent := range agents {
		_, err := kv.Put(ctx, messaging.AgentConfigKey(agent.id), []byte("config"))
		require.NoError(t, err)
	}
	holds, err := js.KeyValue(ctx, messaging.EdgeHoldsBucket)
	require.NoError(t, err)
	_, err = holds.Put(ctx, messaging.HoldKey(uuid.New()), []byte("held"))
	require.NoError(t, err)
}

// testAgent is an enrolled agent: its key pair, and the pool its IPs are in.
type testAgent struct {
	id        uuid.UUID
	name      string
	key       nkeys.KeyPair
	publicKey string
	pool      uuid.UUID
}

func newTestAgent(t *testing.T, name string, pool uuid.UUID) *testAgent {
	t.Helper()
	key, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := key.PublicKey()
	require.NoError(t, err)
	return &testAgent{id: uuid.New(), name: name, key: key, publicKey: public, pool: pool}
}

// connect connects as the agent, with its own inbox prefix, and returns its JetStream context.
func (a *testAgent) connect(t *testing.T, url string) jetstream.JetStream {
	t.Helper()
	nc, err := nats.Connect(url, nats.Nkey(a.publicKey, a.key.Sign), nats.CustomInboxPrefix(AgentInboxPrefix(a.id)))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	return js
}

// watchFirst watches filter and waits for its first entry.
func watchFirst(t *testing.T, kv jetstream.KeyValue, filter, what string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	watcher, err := kv.Watch(ctx, filter)
	require.NoError(t, err, what)
	defer func() { _ = watcher.Stop() }()
	select {
	case entry := <-watcher.Updates():
		require.NotNil(t, entry, what)
	case <-ctx.Done():
		t.Fatalf("%s: no entry", what)
	}
}

// agentStoreFake is the edge_agents and ip_addresses rows of the agents, by public key.
type agentStoreFake map[string]*testAgent

func (s agentStoreFake) ListActiveEdgeAgentsByCredential(_ context.Context, credentialRef *string) ([]db.ListActiveEdgeAgentsByCredentialRow, error) {
	agent, ok := s[*credentialRef]
	if !ok {
		return nil, nil
	}
	return []db.ListActiveEdgeAgentsByCredentialRow{{ID: agent.id, Name: agent.name, ConfigGeneration: 1}}, nil
}

func (s agentStoreFake) ListEdgeAgentPoolIDs(_ context.Context, agentID *uuid.UUID) ([]uuid.UUID, error) {
	for _, agent := range s {
		if agent.id == *agentID {
			return []uuid.UUID{agent.pool}, nil
		}
	}
	return nil, nil
}
