// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package accept_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/accept"
)

func TestCapacityRefusesWhenSessionsRunOut(t *testing.T) {
	c := accept.NewCapacity(2, 1<<20)

	require.NoError(t, c.Admit())
	require.NoError(t, c.Admit())
	require.ErrorIs(t, c.Admit(), accept.ErrBusy)

	c.Leave()
	require.NoError(t, c.Admit(), "a session that leaves frees its slot")
}

func TestCapacityRefusesWhenScratchRunsOut(t *testing.T) {
	c := accept.NewCapacity(10, 100)

	c.UseScratch(100)
	require.ErrorIs(t, c.Admit(), accept.ErrBusy)

	c.FreeScratch(1)
	require.NoError(t, c.Admit())
	assert.EqualValues(t, 99, c.ScratchBytes())
}

func TestNilCapacityAdmitsEverything(t *testing.T) {
	var c *accept.Capacity
	require.NoError(t, c.Admit())
	c.UseScratch(1 << 40)
	c.Leave()
	assert.Zero(t, c.ScratchBytes())
}
