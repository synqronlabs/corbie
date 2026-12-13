// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package recipientset

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
)

// TestNormalizeMember carries the address rules mxRaven enforced: a bare envelope addr-spec,
// lowercased and trimmed, with a display name rejected.
func TestNormalizeMember(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    string
		wantErr bool
	}{
		{name: "plain address is lowercased", value: "  User@Example.COM ", want: "user@example.com"},
		{name: "angle brackets are envelope syntax", value: "<user@example.com>", want: "user@example.com"},
		{name: "plus tag is kept", value: "User+tag@Example.com", want: "user+tag@example.com"},
		{name: "display name is rejected", value: "User <user@example.com>", wantErr: true},
		{name: "empty is rejected", value: "   ", wantErr: true},
		{name: "no domain is rejected", value: "user", wantErr: true},
		{name: "no local part is rejected", value: "@example.com", wantErr: true},
		{name: "two at signs are rejected", value: "a@b@example.com", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := normalizeMember(test.value, "email_address")
			if test.wantErr {
				require.Error(t, err)
				var invalid *api.ValidationError
				require.ErrorAs(t, err, &invalid, "a bad address is a validation failure")
				return
			}
			require.NoError(t, err)
			assert.Equal(t, test.want, got)
		})
	}
}

// TestNormalizeMemberBatchDeduplicatesAfterNormalization checks the counting contract the batch
// result reports: the caller's entries are counted as requested, the distinct normalized addresses
// as normalized.
func TestNormalizeMemberBatchDeduplicatesAfterNormalization(t *testing.T) {
	addresses, requested, err := normalizeMemberBatch([]string{
		"User@Example.com", "user@example.com", "other@example.com",
	})
	require.NoError(t, err)
	assert.Equal(t, 3, requested)
	assert.Equal(t, []string{"user@example.com", "other@example.com"}, addresses)
}

func TestNormalizeMemberBatchNamesTheBadEntry(t *testing.T) {
	_, _, err := normalizeMemberBatch([]string{"user@example.com", "not an address"})
	require.Error(t, err)
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
	require.Len(t, invalid.Fields, 1)
	assert.Equal(t, "/email_addresses/1", invalid.Fields[0].Pointer)
	assert.Contains(t, err.Error(), "email_addresses[1]")
}

func TestNormalizeMemberBatchRefusesEmptyAndOversizedBatches(t *testing.T) {
	_, _, err := normalizeMemberBatch(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "at least one address")

	oversized := make([]string, maxBatchSize+1)
	for i := range oversized {
		oversized[i] = "user@example.com"
	}
	_, _, err = normalizeMemberBatch(oversized)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "1000 addresses or fewer")
}

// TestNormalizeTextTrimsAndTreatsBlankAsAbsent checks the metadata rules: surrounding space is
// dropped, an empty value unsets the column, and the API's length bounds are enforced in runes.
func TestNormalizeTextTrimsAndTreatsBlankAsAbsent(t *testing.T) {
	value := "  Priority recipients  "
	got, err := normalizeText(&value, "display_name", maxDisplayNameRunes)
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "Priority recipients", *got)

	blank := "   "
	got, err = normalizeText(&blank, "display_name", maxDisplayNameRunes)
	require.NoError(t, err)
	assert.Nil(t, got)

	got, err = normalizeText(nil, "description", maxDescriptionRunes)
	require.NoError(t, err)
	assert.Nil(t, got)

	tooLong := strings.Repeat("é", maxDescriptionRunes+1)
	_, err = normalizeText(&tooLong, "description", maxDescriptionRunes)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "4096 characters or fewer")
}
