// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"testing"

	"github.com/stretchr/testify/assert"
	ravenserver "github.com/synqronlabs/raven/server"

	"corbie.sh/config"
)

func TestSubmissionHeaderFixups(t *testing.T) {
	t.Parallel()

	assert.Equal(t, ravenserver.HeaderFixupOptions{}, submissionHeaderFixups(config.SMTPSubmissionHeaderFixups{Enabled: false}))
	assert.Equal(t, ravenserver.AllHeaderFixups(), submissionHeaderFixups(config.SMTPSubmissionHeaderFixups{Enabled: true}))
}
