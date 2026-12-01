package recipientset

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEnforceQuota states the limits contract: a negative limit is unlimited, a write may reach the
// limit but not pass it, and a non-positive increment is always allowed.
func TestEnforceQuota(t *testing.T) {
	tests := []struct {
		name      string
		limit     int32
		usage     int64
		increment int64
		wantErr   bool
	}{
		{name: "a negative limit is unlimited", limit: -1, usage: 1000, increment: 10},
		{name: "below the limit", limit: 10, usage: 4, increment: 5},
		{name: "reaching the limit is allowed", limit: 10, usage: 9, increment: 1},
		{name: "passing the limit fails", limit: 10, usage: 9, increment: 2, wantErr: true},
		{name: "a full workspace fails a create", limit: 3, usage: 3, increment: 1, wantErr: true},
		{name: "a non-positive increment is allowed", limit: 0, usage: 0, increment: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := enforceQuota(ErrSetQuotaExceeded, "recipient_sets", test.limit, test.usage, test.increment)
			if !test.wantErr {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, ErrSetQuotaExceeded)
			assert.Contains(t, err.Error(), "recipient_sets", "the quota's name is carried for the log")
		})
	}
}
