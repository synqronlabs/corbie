// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
)

type fakeHoldStore struct {
	rows []db.ListEffectiveTenantHoldsRow
	err  error
}

func (s fakeHoldStore) ListEffectiveTenantHolds(context.Context) ([]db.ListEffectiveTenantHoldsRow, error) {
	return s.rows, s.err
}

type fakeEntry struct{ value []byte }

func (e fakeEntry) Value() []byte                   { return e.value }
func (e fakeEntry) Revision() uint64                { return 1 }
func (e fakeEntry) Created() time.Time              { return time.Time{} }
func (e fakeEntry) Delta() uint64                   { return 0 }
func (e fakeEntry) Operation() jetstream.KeyValueOp { return jetstream.KeyValuePut }
func (e fakeEntry) Bucket() string                  { return bus.EdgeHoldsBucket }
func (e fakeEntry) Key() string                     { return "" }

type fakeBucket struct {
	values  map[string][]byte
	puts    int
	deletes int
}

func newFakeBucket() *fakeBucket { return &fakeBucket{values: map[string][]byte{}} }

func (b *fakeBucket) Get(_ context.Context, key string) (jetstream.KeyValueEntry, error) {
	value, ok := b.values[key]
	if !ok {
		return nil, jetstream.ErrKeyNotFound
	}
	return fakeEntry{value: value}, nil
}

func (b *fakeBucket) Put(_ context.Context, key string, value []byte) (uint64, error) {
	b.puts++
	b.values[key] = append([]byte(nil), value...)
	return 1, nil
}

func (b *fakeBucket) Delete(_ context.Context, key string, _ ...jetstream.KVDeleteOpt) error {
	b.deletes++
	delete(b.values, key)
	return nil
}

func (b *fakeBucket) Keys(context.Context, ...jetstream.WatchOpt) ([]string, error) {
	// As *jetstream.KeyValue does, an empty bucket is an error rather than an empty list.
	if len(b.values) == 0 {
		return nil, jetstream.ErrNoKeysFound
	}
	keys := make([]string, 0, len(b.values))
	for key := range b.values {
		keys = append(keys, key)
	}
	return keys, nil
}

func holdsValue(t *testing.T, access, outbound bool, updated time.Time) []byte {
	t.Helper()
	value, err := proto.Marshal(&events.TenantHolds{Access: access, Outbound: outbound, UpdatedAtUnixMs: updated.UnixMilli()})
	require.NoError(t, err)
	return value
}

func TestHoldReconcileRepublishesAndPrunes(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	held := uuid.New()
	stale := uuid.New()

	bucket := newFakeBucket()
	// The held workspace's entry is already correct: the scan must not rewrite it.
	bucket.values[bus.HoldKey(held)] = holdsValue(t, true, false, now)
	// A key for a workspace that is no longer held must go.
	bucket.values[bus.HoldKey(stale)] = holdsValue(t, false, true, now.Add(-time.Hour))
	// An unrelated key must be left alone.
	bucket.values["agents.config"] = []byte("x")

	driver := newHoldReconcileDriver(slog.New(slog.DiscardHandler), fakeHoldStore{rows: []db.ListEffectiveTenantHoldsRow{{
		TenantID: held, Access: true, Outbound: false,
		UpdatedAt: pgtype.Timestamptz{Time: now, Valid: true},
	}}}, bucket)
	require.NoError(t, driver.Scan(ctx, nil))

	assert.Equal(t, 0, bucket.puts, "an unchanged entry is not rewritten")
	assert.Equal(t, 1, bucket.deletes)
	assert.NotContains(t, bucket.values, bus.HoldKey(stale))
	assert.Contains(t, bucket.values, "agents.config")
}

// With no held workspace the bucket is empty, which is the normal state, not a failed scan.
func TestHoldReconcileAcceptsAnEmptyBucket(t *testing.T) {
	bucket := newFakeBucket()
	driver := newHoldReconcileDriver(slog.New(slog.DiscardHandler), fakeHoldStore{}, bucket)

	require.NoError(t, driver.Scan(context.Background(), nil))
	assert.Zero(t, bucket.deletes)
}

func TestHoldReconcilePublishesNewHolds(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	held := uuid.New()
	bucket := newFakeBucket()

	driver := newHoldReconcileDriver(slog.New(slog.DiscardHandler), fakeHoldStore{rows: []db.ListEffectiveTenantHoldsRow{{
		TenantID: held, Access: false, Outbound: true,
		UpdatedAt: pgtype.Timestamptz{Time: now, Valid: true},
	}}}, bucket)
	require.NoError(t, driver.Scan(ctx, nil))

	require.Equal(t, 1, bucket.puts)
	assert.Equal(t, holdsValue(t, false, true, now), bucket.values[bus.HoldKey(held)])
}
