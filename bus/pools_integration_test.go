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
