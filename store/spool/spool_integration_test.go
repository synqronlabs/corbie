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
	"sync"
	"testing"
	"time"

	"uuid"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/testcontainers/testcontainers-go"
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
