// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package telemetry

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestHashLogValueIsStable(t *testing.T) {
	assert.Equal(t, HashLogValue("User@example.com"), HashLogValue(" user@example.com "))
	assert.NotEmpty(t, HashLogValue("user@example.com"))
	assert.Empty(t, HashLogValue(""))
}

func TestMailboxDomain(t *testing.T) {
	assert.Equal(t, "example.com", MailboxDomain("User@example.com"))
	assert.Equal(t, "example.com", MailboxDomain("User Name <User@example.com>"))
	assert.Empty(t, MailboxDomain("not-an-address"))
}

func TestHostFromAddr(t *testing.T) {
	assert.Equal(t, "198.51.100.10", HostFromAddr("198.51.100.10:2525"))
	assert.Equal(t, "example.com", HostFromAddr("example.com"))
	assert.Empty(t, HostFromAddr(""))
}
