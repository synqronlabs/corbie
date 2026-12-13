// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/synqronlabs/raven/mail"
)

func TestWithRecipientAddressRecomputesSMTPUTF8(t *testing.T) {
	input := mtaTaskInput{
		mailFrom:        "sender@example.test",
		originalHeaders: mail.Headers{{Name: "Subject", Value: "hello"}},
		requiresUTF8:    false,
	}

	ascii := input.withRecipientAddress("forward@example.test")
	assert.False(t, ascii.requiresUTF8)
	assert.Equal(t, "forward@example.test", ascii.recipient.address)

	nonASCII := input.withRecipientAddress("forward@例え.jp")
	assert.True(t, nonASCII.requiresUTF8)
	assert.Equal(t, "forward@例え.jp", nonASCII.recipient.address)
}
