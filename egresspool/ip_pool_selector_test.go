package egresspool

import (
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

func TestSelectIPPoolIgnoresTheOrderOfThePools(t *testing.T) {
	t.Parallel()

	pools := []db.IpPool{
		newTestIPPool("00000000-0000-0000-0000-0000000000a1", "tx-a", StreamTypeTransactional),
		newTestIPPool("00000000-0000-0000-0000-0000000000b2", "tx-b", StreamTypeTransactional),
	}
	reorderedPools := []db.IpPool{pools[1], pools[0]}

	for i := range 100 {
		recipient := fmt.Sprintf("recipient-%d@example.test", i)
		selected, err := SelectIPPool(recipient, StreamTypeTransactional, pools)
		require.NoError(t, err)
		reselected, err := SelectIPPool(recipient, StreamTypeTransactional, reorderedPools)
		require.NoError(t, err)
		assert.Equal(t, selected.ID, reselected.ID)
	}
}

func TestSelectIPPoolSharesFollowTheWeights(t *testing.T) {
	t.Parallel()

	warm := newTestIPPool("00000000-0000-0000-0000-0000000000a1", "warm", StreamTypeTransactional)
	fresh := newTestIPPool("00000000-0000-0000-0000-0000000000b2", "fresh", StreamTypeTransactional)
	warm.Weight, fresh.Weight = 95, 5

	const recipients = 20000
	freshCount := 0
	for i := range recipients {
		selected, err := SelectIPPool(fmt.Sprintf("r%d@example.test", i), StreamTypeTransactional, []db.IpPool{warm, fresh})
		require.NoError(t, err)
		if selected.ID == fresh.ID {
			freshCount++
		}
	}
	assert.InDelta(t, 0.05, float64(freshCount)/recipients, 0.01, "a pool at weight 5 of 100 takes about 5%%")
}

func TestSelectIPPoolMovesOnlyTheNewPoolsShare(t *testing.T) {
	t.Parallel()

	before := []db.IpPool{
		newTestIPPool("00000000-0000-0000-0000-0000000000a1", "tx-a", StreamTypeTransactional),
		newTestIPPool("00000000-0000-0000-0000-0000000000b2", "tx-b", StreamTypeTransactional),
	}
	added := newTestIPPool("00000000-0000-0000-0000-0000000000c3", "tx-c", StreamTypeTransactional)
	after := append([]db.IpPool{added}, before...)

	for i := range 2000 {
		recipient := fmt.Sprintf("r%d@example.test", i)
		was, err := SelectIPPool(recipient, StreamTypeTransactional, before)
		require.NoError(t, err)
		now, err := SelectIPPool(recipient, StreamTypeTransactional, after)
		require.NoError(t, err)
		if now.ID != was.ID {
			assert.Equal(t, added.ID, now.ID, "a recipient moves only to the new pool")
		}
	}
}

func TestSelectIPPoolSkipsPoolsWithoutWeight(t *testing.T) {
	t.Parallel()

	pool := newTestIPPool("00000000-0000-0000-0000-0000000000a1", "tx-a", StreamTypeTransactional)
	pool.Weight = 0

	_, err := SelectIPPool("recipient@example.test", StreamTypeTransactional, []db.IpPool{pool})
	assert.ErrorIs(t, err, ErrNoEligibleIPPools)
}

func TestSelectIPPoolNormalizesRecipientAndStreamType(t *testing.T) {
	t.Parallel()

	pools := []db.IpPool{
		newTestIPPool("00000000-0000-0000-0000-0000000000a1", "tx-a", StreamTypeTransactional),
		newTestIPPool("00000000-0000-0000-0000-0000000000b2", "tx-b", StreamTypeTransactional),
	}

	selected, err := SelectIPPool(" Recipient@Example.Test ", " TRANSACTIONAL ", pools)
	require.NoError(t, err)

	reselected, err := SelectIPPool("recipient@example.test", StreamTypeTransactional, pools)
	require.NoError(t, err)

	assert.Equal(t, selected.ID, reselected.ID)
}

func TestSelectIPPoolSelectsSingleCandidate(t *testing.T) {
	t.Parallel()

	pools := []db.IpPool{
		newTestIPPool("00000000-0000-0000-0000-0000000000d4", "marketing-a", StreamTypeMarketing),
	}

	selected, err := SelectIPPool("recipient@example.test", StreamTypeMarketing, pools)
	require.NoError(t, err)

	assert.Equal(t, "marketing-a", selected.Name)
	assert.Equal(t, StreamTypeMarketing, selected.StreamType)
}

func TestSelectIPPoolRejectsInvalidInput(t *testing.T) {
	t.Parallel()

	pools := []db.IpPool{
		newTestIPPool("00000000-0000-0000-0000-0000000000a1", "tx-a", StreamTypeTransactional),
	}

	_, err := SelectIPPool("", StreamTypeTransactional, pools)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrEmptyRecipientAddress)

	_, err = SelectIPPool("recipient@example.test", "bulk", pools)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrInvalidStreamType)

	_, err = SelectIPPool("recipient@example.test", StreamTypeMarketing, nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrNoEligibleIPPools)
}

func newTestIPPool(id, name, streamType string) db.IpPool {
	return db.IpPool{
		ID:         uuid.MustParse(id),
		Name:       name,
		StreamType: streamType,
		Weight:     100,
	}
}
