package egresspool

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

func TestSelectIPPoolUsesCallerSuppliedOrder(t *testing.T) {
	t.Parallel()

	pools := []db.IpPool{
		newTestIPPool("00000000-0000-0000-0000-0000000000a1", "tx-a", StreamTypeTransactional),
		newTestIPPool("00000000-0000-0000-0000-0000000000b2", "tx-b", StreamTypeTransactional),
	}
	reorderedPools := []db.IpPool{pools[1], pools[0]}

	selected, err := SelectIPPool("recipient@example.test", StreamTypeTransactional, pools)
	require.NoError(t, err)

	reselected, err := SelectIPPool("recipient@example.test", StreamTypeTransactional, reorderedPools)
	require.NoError(t, err)

	assert.NotEqual(t, selected.ID, reselected.ID)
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
	}
}
