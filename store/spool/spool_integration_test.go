// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package spool_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
	natsmod "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"

	"corbie.sh/store/objectkey"
	"corbie.sh/store/spool"
)

const mib = 1 << 20

func TestIntegrationPutAndGetStream100MiBWithinAMemoryBound(t *testing.T) {
	ctx := context.Background()
	js := newJetStream(t)
	require.NoError(t, spool.CreateBucket(ctx, js, spool.BucketConfig{MaxAge: time.Hour, MaxBytes: 512 * mib, Replicas: 1}))
	s, err := spool.Open(ctx, js)
	require.NoError(t, err)

	path, digest := writeMessage(t, 100*mib)
	key := newKey()

	var put spool.Object
	peak := peakHeapGrowth(t, func() {
		put, err = s.PutFile(ctx, key, path)
	})
	require.NoError(t, err)
	assert.Equal(t, int64(100*mib), put.Size)
	assert.Equal(t, digest, put.SHA256)
	t.Logf("put: peak heap growth %d MiB", peak/mib)
	assert.Less(t, peak, uint64(32*mib), "a 100 MiB put must not hold the message in memory")

	h := sha256.New()
	var got spool.Object
	peak = peakHeapGrowth(t, func() {
		got, err = s.Get(ctx, key, h)
	})
	require.NoError(t, err)
	assert.Equal(t, digest, h.Sum(nil))
	assert.Equal(t, put, got)

	described, err := s.Stat(ctx, key)
	require.NoError(t, err)
	assert.Equal(t, put, described, "stat describes the object as stored")
	_, err = s.Stat(ctx, newKey())
	require.ErrorIs(t, err, spool.ErrNotFound)
	t.Logf("get: peak heap growth %d MiB", peak/mib)
	assert.Less(t, peak, uint64(32*mib), "a 100 MiB get must not hold the message in memory")
}

func TestIntegrationTheByteBudgetRefusesAWrite(t *testing.T) {
	ctx := context.Background()
	js := newJetStream(t)
	require.NoError(t, spool.CreateBucket(ctx, js, spool.BucketConfig{MaxAge: time.Hour, MaxBytes: 3 * mib, Replicas: 1}))
	s, err := spool.Open(ctx, js)
	require.NoError(t, err)

	first, second := newKey(), newKey()
	_, err = s.Put(ctx, first, bytes.NewReader(make([]byte, 2*mib)))
	require.NoError(t, err)

	_, err = s.Put(ctx, second, bytes.NewReader(make([]byte, 2*mib)))
	require.ErrorIs(t, err, spool.ErrFull)

	// The earlier message is still there: nothing was discarded to make room.
	got, err := s.Get(ctx, first, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, int64(2*mib), got.Size)
	_, err = s.Get(ctx, second, io.Discard)
	require.ErrorIs(t, err, spool.ErrNotFound)
}

func TestIntegrationKeysMustBeSpoolKeys(t *testing.T) {
	ctx := context.Background()
	js := newJetStream(t)
	require.NoError(t, spool.CreateBucket(ctx, js, spool.BucketConfig{MaxAge: time.Hour, MaxBytes: 8 * mib, Replicas: 1}))
	s, err := spool.Open(ctx, js)
	require.NoError(t, err)

	_, err = s.Put(ctx, "../../etc/passwd", bytes.NewReader([]byte("x")))
	require.Error(t, err)
	_, err = s.Get(ctx, "attacker-chosen", io.Discard)
	require.Error(t, err)
	_, err = s.Stat(ctx, "attacker-chosen")
	require.Error(t, err)
}

func TestIntegrationOpenNeverCreatesTheBucket(t *testing.T) {
	_, err := spool.Open(context.Background(), newJetStream(t))
	require.ErrorIs(t, err, jetstream.ErrBucketNotFound)
}

// A reader must find a freshly written large object through any replica of a replicated stream.
// The reader has no direct-get permission, so the test fails if spool metadata lookup uses the
// replica-local direct-get path instead of the leader-routed message-get API.
func TestIntegrationReplicatedMetadataReadFromEveryReplica(t *testing.T) {
	ctx := t.Context()
	urls := newReplicatedNATS(t, 3)
	admin, err := nats.Connect(urls[0], nats.UserInfo("admin", "admin"), nats.Timeout(10*time.Second))
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := jetstream.New(admin)
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		return spool.CreateBucket(ctx, js, spool.BucketConfig{MaxAge: time.Hour, MaxBytes: 512 * mib, Replicas: 3}) == nil
	}, 30*time.Second, 200*time.Millisecond, "the replicated spool bucket was not created")
	stream, err := js.Stream(ctx, "OBJ_SPOOL")
	require.NoError(t, err)
	streamInfo, err := stream.Info(ctx)
	require.NoError(t, err)
	require.Equal(t, 3, streamInfo.Config.Replicas)

	writer, err := spool.Open(ctx, js)
	require.NoError(t, err)
	path, digest := writeMessage(t, 25*mib)
	key := newKey()
	put, err := writer.PutFile(ctx, key, path)
	require.NoError(t, err)
	assert.Equal(t, int64(25*mib), put.Size)
	assert.Equal(t, digest, put.SHA256)

	for i, url := range urls {
		t.Run(fmt.Sprintf("replica-%d", i+1), func(t *testing.T) {
			nc, err := nats.Connect(url, nats.UserInfo("reader", "reader"), nats.Timeout(10*time.Second))
			require.NoError(t, err)
			t.Cleanup(nc.Close)
			readerJS, err := jetstream.New(nc)
			require.NoError(t, err)
			reader, err := spool.Open(ctx, readerJS)
			require.NoError(t, err)

			object, err := reader.Stat(ctx, key)
			require.NoError(t, err, "stat metadata through replica %d", i+1)
			assert.Equal(t, put, object)

			got, err := reader.Get(ctx, key, io.Discard)
			require.NoError(t, err, "read the object through replica %d", i+1)
			assert.Equal(t, put, got)
		})
	}
}

func newReplicatedNATS(t *testing.T, nodes int) []string {
	t.Helper()
	ctx := t.Context()
	net, err := network.New(ctx)
	require.NoError(t, err)
	t.Cleanup(func() { _ = net.Remove(context.Background()) })
	names := make([]string, nodes)
	for i := range names {
		names[i] = fmt.Sprintf("nats-%d", i+1)
	}
	urls := make([]string, 0, nodes)
	for i, name := range names {
		route := names[(i+1)%nodes]
		config := fmt.Sprintf(`server_name: %s
port: 4222
http_port: 8222
jetstream {
  store_dir: /tmp/js
  max_file_store: 2GB
}
cluster {
  name: nats
  port: 6222
  routes: [ nats-route://%s:6222 ]
}
authorization {
  users: [
    { user: "admin", password: "admin" }
    { user: "reader", password: "reader", permissions: {
        publish: { allow: [
          "$JS.API.STREAM.INFO.OBJ_SPOOL",
          "$JS.API.STREAM.MSG.GET.OBJ_SPOOL",
          "$JS.API.CONSUMER.CREATE.OBJ_SPOOL.*.$O.SPOOL.C.>",
          "$JS.API.CONSUMER.INFO.OBJ_SPOOL.*",
          "$JS.API.CONSUMER.DELETE.OBJ_SPOOL.*",
          "$JS.API.CONSUMER.MSG.NEXT.OBJ_SPOOL.*"
        ] }
        subscribe: { allow: ["_INBOX.>"] }
      }
    }
  ]
}
`, name, route)
		ctr, err := natsmod.Run(ctx, "nats:2.14.5-alpine",
			natsmod.WithConfigFile(strings.NewReader(config)),
			network.WithNetwork([]string{name}, net),
			testcontainers.WithWaitStrategy(wait.ForLog("Server is ready").WithStartupTimeout(60*time.Second)),
		)
		require.NoError(t, err)
		t.Cleanup(func() { _ = ctr.Terminate(context.Background()) })
		url, err := ctr.ConnectionString(ctx)
		require.NoError(t, err)
		urls = append(urls, url)
	}
	return urls
}

func newKey() string {
	return objectkey.SpoolKey(uuid.NewV7(), time.Now(), uuid.NewV7())
}

// writeMessage writes size pseudo-random bytes to a temporary file and returns its path and digest.
func writeMessage(t *testing.T, size int) (string, []byte) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "message.eml")
	f, err := os.Create(path)
	require.NoError(t, err)
	h := sha256.New()
	block := make([]byte, mib)
	for i := range size / mib {
		for j := range block {
			block[j] = byte(i*31 + j*7)
		}
		_, err := io.MultiWriter(f, h).Write(block)
		require.NoError(t, err)
	}
	require.NoError(t, f.Close())
	return path, h.Sum(nil)
}

// peakHeapGrowth runs fn while sampling the heap, and returns the largest growth over the heap in
// use before it started.
func peakHeapGrowth(t *testing.T, fn func()) uint64 {
	t.Helper()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	base := stats.HeapInuse

	var (
		mu   sync.Mutex
		peak uint64
		done = make(chan struct{})
		wg   sync.WaitGroup
	)
	wg.Go(func() {
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				var s runtime.MemStats
				runtime.ReadMemStats(&s)
				mu.Lock()
				if s.HeapInuse > base && s.HeapInuse-base > peak {
					peak = s.HeapInuse - base
				}
				mu.Unlock()
			}
		}
	})
	fn()
	close(done)
	wg.Wait()
	return peak
}

// newJetStream starts NATS with JetStream and returns a JetStream handle for it.
func newJetStream(t *testing.T) jetstream.JetStream {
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
	nc, err := nats.Connect(fmt.Sprintf("nats://%s:%s", host, port.Port()))
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	require.NoError(t, err)
	return js
}
