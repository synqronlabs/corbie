// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateNormalizesTheInput(t *testing.T) {
	valid, err := validInput().validate()
	require.NoError(t, err)
	secret := valid.secret

	assert.Equal(t, "Archive", valid.displayName)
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

	valid, err := in.validate()
	require.NoError(t, err)
	assert.Empty(t, valid.secret.EndpointURL, "an empty endpoint uses the AWS endpoint for the region")
	assert.Equal(t, "  ", valid.config.EndpointURL, "a read returns the endpoint as written")
}

// TestValidateRefusesCredentialsInTheEndpoint keeps a password in the URL from being stored with
// the configuration and returned by reads; credentials go in access_key and secret_key.
func TestValidateRefusesCredentialsInTheEndpoint(t *testing.T) {
	for _, endpoint := range []string{"https://user:pw@s3.example.com", "https://user@s3.example.com"} {
		in := validInput()
		in.EndpointURL = endpoint

		_, err := in.validate()
		require.Error(t, err, endpoint)
		assert.Contains(t, err.Error(), "user information")
	}
}

// TestValidateKeepsTheConfigurationAsWritten is what a read returns: every value byte for byte,
// while the secret the archive worker connects with is normalized.
func TestValidateKeepsTheConfigurationAsWritten(t *testing.T) {
	in := validInput()
	in.BucketName, in.Region, in.EndpointURL = " Bucket ", " us-east-1 ", " https://S3.example.com/path/ "
	in.AccessKey, in.SecretKey = " access ", "sécret"

	valid, err := in.validate()
	require.NoError(t, err)

	assert.Equal(t, Config{
		BucketName: " Bucket ", Region: " us-east-1 ", EndpointURL: " https://S3.example.com/path/ ",
		ForcePathStyle: true, AccessKey: " access ", SecretKeyLength: 6,
	}, valid.config, "the secret key's length counts code points, not bytes")
	assert.Equal(t, "Bucket", valid.secret.BucketName)
	assert.Equal(t, "us-east-1", valid.secret.Region)
	assert.Equal(t, "https://S3.example.com/path", valid.secret.EndpointURL)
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
			_, err := in.validate()
			assert.Error(t, err)
		})
	}
}
