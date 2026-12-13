// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package dnsname

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalize(t *testing.T) {
	name, err := Normalize("domain_name", " Mail.Example.COM. ")
	require.NoError(t, err)
	assert.Equal(t, "mail.example.com", name)

	for _, value := range []string{"", "localhost", "*.example.com", "192.0.2.1", "example", "-bad.example"} {
		_, err := Normalize("domain_name", value)
		require.Error(t, err, value)
		var invalid *Error
		require.ErrorAs(t, err, &invalid)
		assert.NotEmpty(t, invalid.Detail)
	}
}

func TestNormalizeNamesTheCallersField(t *testing.T) {
	_, err := Normalize("recipient_domain", "bad_domain")
	var invalid *Error
	require.ErrorAs(t, err, &invalid)
	assert.Contains(t, invalid.Detail, "recipient_domain")
}
