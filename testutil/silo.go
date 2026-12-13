// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package testutil

import (
	"context"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Fixed Silo test-container credentials. They are test-only values and never
// used outside integration tests.
const (
	SiloAccessKey = "corbie-access-key"
	SiloSecretKey = "corbie-secret-key" //nolint:gosec // fixed test-only Silo credentials
)

// siloImage is a pinned Silo release rather than a floating tag so that
// integration behavior does not change without a review. Silo is the
// community-maintained MinIO fork; it keeps the MinIO S3 API, MINIO_*
// environment variables, and reserved health routes.
const siloImage = "pgsty/silo:RELEASE.2026-10-18T00-00-00Z"

// SiloContainer describes a running Silo test container via its externally
// reachable S3 endpoint. The container is removed when the test finishes.
type SiloContainer struct {
	Endpoint string
}

// NewSilo starts a Silo container and returns its externally reachable S3
// endpoint. The container is removed automatically when the test finishes.
func NewSilo(tb testing.TB) SiloContainer {
	tb.Helper()
	ctx := context.Background()

	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Image:        siloImage,
		ExposedPorts: []string{"9000/tcp"},
		Env: map[string]string{
			"MINIO_ROOT_USER":     SiloAccessKey,
			"MINIO_ROOT_PASSWORD": SiloSecretKey,
		},
		Cmd: []string{"server", "/data"},
		WaitingFor: wait.ForHTTP("/minio/health/ready").
			WithPort("9000/tcp").
			WithStartupTimeout(60 * time.Second),
		Started: true,
	})
	if err != nil {
		tb.Fatalf("testutil: start silo container: %v", err)
	}
	tb.Cleanup(func() {
		if err := ctr.Terminate(ctx); err != nil {
			tb.Errorf("testutil: terminate silo container: %v", err)
		}
	})

	endpoint, err := ctr.PortEndpoint(ctx, "9000/tcp", "http")
	if err != nil {
		tb.Fatalf("testutil: silo endpoint: %v", err)
	}
	return SiloContainer{Endpoint: endpoint}
}
