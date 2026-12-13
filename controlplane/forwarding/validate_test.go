// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package forwarding

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
)

func TestNormalizeCreateTrimsWhatItStores(t *testing.T) {
	in, err := normalizeCreate(CreateInput{
		DestinationRef: "  fwd_ops  ",
		DisplayName:    "  Operations  ",
		EmailAddress:   "  ops@partner.test  ",
	})

	require.NoError(t, err)
	assert.Equal(t, CreateInput{
		DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "ops@partner.test",
	}, in)
}

func TestNormalizeCreateNamesTheInvalidField(t *testing.T) {
	_, err := normalizeCreate(CreateInput{DestinationRef: "fwd_ops", DisplayName: "Operations", EmailAddress: "ops@"})

	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)
	require.Len(t, invalid.Fields, 1)
	assert.Equal(t, "/email_address", invalid.Fields[0].Pointer)
}

func TestNormalizeReason(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    string
		wantErr bool
	}{
		{"trims", "  owner asked support  ", "owner asked support", false},
		{"blank", "   ", "", true},
		{"at the limit", strings.Repeat("r", maxVerificationReason), strings.Repeat("r", maxVerificationReason), false},
		{"past the limit", strings.Repeat("r", maxVerificationReason+1), "", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeReason(tc.value)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestDeliveryStatusNamesTheContractsWord(t *testing.T) {
	assert.Equal(t, "superseded", deliveryStatus("cancelled"))
	assert.Equal(t, "queued", deliveryStatus("queued"))
}
