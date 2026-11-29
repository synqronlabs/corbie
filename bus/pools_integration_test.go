//go:build integration

package bus_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/bus"
	"corbie.sh/testutil"
)

// A pool's stream and consumer are created once, a repeat changes nothing, and a pool past the
// reserve's shares is refused.
func TestEnsurePoolStreamIsIdempotentAndBounded(t *testing.T) {
	client := testutil.NewNATSClient(t)
	ctx := context.Background()
	first := uuid.New()

	require.NoError(t, client.EnsurePoolStream(ctx, first))
	require.NoError(t, client.EnsurePoolStream(ctx, first), "ensuring twice is safe")

	stream, err := client.JetStream().Stream(ctx, bus.PoolStreamName(first))
	require.NoError(t, err)
	info, err := stream.Info(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{bus.PoolSubject(first)}, info.Config.Subjects)
	assert.Equal(t, bus.PoolStreamSpecification(client.StreamProfile(), first).MaxBytes, info.Config.MaxBytes)
	consumer, err := stream.Consumer(ctx, bus.PoolConsumerName)
	require.NoError(t, err)
	assert.Equal(t, bus.PoolConsumerName, consumer.CachedInfo().Config.Durable)

	for range client.StreamProfile().MaxPools() - 1 {
		require.NoError(t, client.EnsurePoolStream(ctx, uuid.New()))
	}
	require.ErrorIs(t, client.EnsurePoolStream(ctx, uuid.New()), bus.ErrTooManyPools)
	require.NoError(t, client.EnsurePoolStream(ctx, first), "an existing pool is still ensured when the reserve is full")
}

// Bootstrap creates the edge agents' streams and buckets with the profile's budgets.
func TestBootstrapCreatesEdgeStreamsAndBuckets(t *testing.T) {
	client := testutil.NewNATSClient(t)
	ctx := context.Background()

	require.NoError(t, client.BootstrapStreams(ctx))
	require.NoError(t, client.BootstrapBuckets(ctx))
	require.NoError(t, client.BootstrapBuckets(ctx), "bootstrapping twice is safe")

	require.NoError(t, client.VerifyStream(ctx, bus.OutcomesStreamName, bus.OutcomeSubject(uuid.New())))
	require.NoError(t, client.VerifyStream(ctx, bus.EdgeReportsStreamName, bus.EdgeReportSubject(uuid.New())))
	require.NoError(t, client.VerifyStream(ctx, bus.RelayStreamName, bus.RelaySubject))
	for _, spec := range bus.BucketSpecifications(client.StreamProfile()) {
		kv, err := client.JetStream().KeyValue(ctx, spec.Bucket)
		require.NoError(t, err, spec.Bucket)
		status, err := kv.Status(ctx)
		require.NoError(t, err, spec.Bucket)
		assert.Equal(t, spec.Bucket, status.Bucket())
	}
}
