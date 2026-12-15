// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package storage

import (
	"errors"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"corbie.sh/controlplane/api"
	"corbie.sh/secrets"
)

// constraintReferenced is the constraint the reference-protection trigger raises when a published
// script references an integration and the change would break it.
const constraintReferenced = "tenant_resource_referenced"

// Input is the configuration and credentials a create or a replace stores. OpenBao holds them all
// as one secret, normalized, for the archive worker; Postgres holds the configuration as written
// and the secret key's length, for reads.
type Input struct {
	DisplayName    string
	AccessKey      string
	SecretKey      string
	BucketName     string
	Region         string
	EndpointURL    string
	ForcePathStyle bool
}

// checked is a validated input: the row's display name, the secret the archive worker connects
// with, and the configuration as the client wrote it.
type checked struct {
	displayName string
	secret      secrets.StorageIntegrationSecret
	config      Config
}

// validate checks the input. It mirrors mxRaven's checks: a display name, both credential halves, a
// bucket, a region, and an optional absolute HTTP(S) endpoint without query or fragment. The
// secret's bucket, region, and endpoint are normalized; the configuration keeps every value as
// given, so a read returns what the client wrote.
func (in Input) validate() (checked, error) {
	displayName, err := api.DisplayName(in.DisplayName)
	if err != nil {
		return checked{}, err
	}
	if strings.TrimSpace(in.AccessKey) == "" {
		return checked{}, invalidField("access_key", "access_key is required")
	}
	if strings.TrimSpace(in.SecretKey) == "" {
		return checked{}, invalidField("secret_key", "secret_key is required")
	}
	bucketName := strings.TrimSpace(in.BucketName)
	if bucketName == "" {
		return checked{}, invalidField("bucket_name", "bucket_name is required")
	}
	region := strings.TrimSpace(in.Region)
	if region == "" {
		return checked{}, invalidField("region", "region is required")
	}
	endpointURL, err := normalizeEndpointURL(in.EndpointURL)
	if err != nil {
		return checked{}, err
	}
	return checked{
		displayName: displayName,
		secret: secrets.StorageIntegrationSecret{
			AccessKey:      in.AccessKey,
			SecretKey:      in.SecretKey,
			BucketName:     bucketName,
			Region:         region,
			EndpointURL:    endpointURL,
			ForcePathStyle: in.ForcePathStyle,
		},
		config: configOf(in.BucketName, in.Region, in.EndpointURL, in.ForcePathStyle, in.AccessKey, in.SecretKey),
	}, nil
}

// normalizeEndpointURL drops trailing slashes from the endpoint and, when it is set, requires an
// absolute HTTP(S) URL without user information, a query, or a fragment. An empty endpoint uses the AWS endpoint for the
// bucket's region.
func normalizeEndpointURL(value string) (string, error) {
	trimmed := strings.TrimRight(strings.TrimSpace(value), "/")
	if trimmed == "" {
		return "", nil
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return "", invalidField("endpoint_url", "endpoint_url must be a valid URL")
	}
	switch {
	case parsed.Scheme != "https" && parsed.Scheme != "http":
		return "", invalidField("endpoint_url", "endpoint_url must use http or https")
	case parsed.Host == "":
		return "", invalidField("endpoint_url", "endpoint_url must include a host")
	case parsed.User != nil:
		// Credentials belong in access_key and secret_key, which OpenBao keeps; a URL's would be
		// stored and returned with the configuration.
		return "", invalidField("endpoint_url", "endpoint_url must not include user information")
	case parsed.RawQuery != "" || parsed.Fragment != "":
		return "", invalidField("endpoint_url", "endpoint_url must not include query or fragment")
	}
	return parsed.String(), nil
}

func invalidField(field, detail string) error {
	return api.Invalid(detail, api.FieldError{Pointer: "/" + field, Code: "invalid", Detail: detail})
}

// constraintOn reports whether err is a Postgres constraint violation of the named constraint.
func constraintOn(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.ConstraintName == constraint
}
