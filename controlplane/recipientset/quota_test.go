// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"corbie.sh/quota"
)

// TestQuotaErrorMapping keeps the resource's problem codes while the shared enforcer owns the
// limit arithmetic.
func TestQuotaErrorMapping(t *testing.T) {
	exceeded := &quota.Error{Resource: quota.RecipientSets, Limit: 3, Usage: 3}
	require.ErrorIs(t, setQuotaError(exceeded), ErrSetQuotaExceeded)
	require.ErrorIs(t, memberQuotaError(exceeded), ErrMemberQuotaExceeded)

	other := errors.New("database unavailable")
	require.NotErrorIs(t, setQuotaError(other), ErrSetQuotaExceeded)
	require.NotErrorIs(t, memberQuotaError(other), ErrMemberQuotaExceeded)
}
