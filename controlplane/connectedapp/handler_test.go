// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package connectedapp

import (
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/assert"

	"corbie.sh/controlplane/api/gen"
)

func TestToAPIReportsInstallationStatus(t *testing.T) {
	approved := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	revoked := approved.Add(time.Hour)

	active := toAPI(Installation{ID: uuid.New(), Status: "active", ApprovedAt: approved})
	assert.Equal(t, gen.ConnectedAppInstallationStatusActive, active.Status)
	assert.False(t, active.RevokedAt.IsSet(), "an active installation has no revoked_at")

	gone := toAPI(Installation{ID: uuid.New(), Status: "revoked", ApprovedAt: approved, RevokedAt: &revoked})
	assert.Equal(t, gen.ConnectedAppInstallationStatusRevoked, gone.Status)
	assert.Equal(t, revoked, gone.RevokedAt.Value)
}
