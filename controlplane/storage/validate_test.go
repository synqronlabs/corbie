// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateNormalizesTheInput(t *testing.T) {
	displayName, secret, err := validInput().validate()
	require.NoError(t, err)

	assert.Equal(t, "Archive", displayName)
	assert.Equal(t, "access", secret.AccessKey, "credentials are stored exactly as given")
	assert.Equal(t, "secret", secret.SecretKey)
	assert.Equal(t, "bucket", secret.BucketName)
	assert.Equal(t, "us-east-1", secret.Region)
	assert.Equal(t, "https://s3.example.com", secret.EndpointURL)
	assert.True(t, secret.ForcePathStyle)
}

func TestValidateAcceptsAnEmptyEndpoint(t *testing.T) {
	in := validInput()
	in.EndpointURL = "  "

	_, secret, err := in.validate()
	require.NoError(t, err)
	assert.Empty(t, secret.EndpointURL, "an empty endpoint uses the AWS endpoint for the region")
}

func TestValidateRejectsBadInput(t *testing.T) {
	for name, mutate := range map[string]func(*Input){
		"blank display name":    func(in *Input) { in.DisplayName = " " },
		"blank access key":      func(in *Input) { in.AccessKey = " " },
		"blank secret key":      func(in *Input) { in.SecretKey = "" },
		"blank bucket":          func(in *Input) { in.BucketName = " " },
		"blank region":          func(in *Input) { in.Region = "" },
		"non-http endpoint":     func(in *Input) { in.EndpointURL = "ftp://s3.example.com" },
		"endpoint without host": func(in *Input) { in.EndpointURL = "https://" },
		"endpoint with query":   func(in *Input) { in.EndpointURL = "https://s3.example.com/?x=1" },
		"endpoint with fragment": func(in *Input) {
			in.EndpointURL = "https://s3.example.com/#f"
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := validInput()
			mutate(&in)
			_, _, err := in.validate()
			assert.Error(t, err)
		})
	}
}
