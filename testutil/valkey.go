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

// valkeyImage matches the image the deployments run.
const valkeyImage = "valkey/valkey:8.1.8-alpine"

// NewValkey starts a Valkey container for the test and returns its host:port.
func NewValkey(tb testing.TB) string {
	tb.Helper()
	ctx := context.Background()
	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Image:        valkeyImage,
		ExposedPorts: []string{"6379/tcp"},
		WaitingFor:   wait.ForListeningPort("6379/tcp").WithStartupTimeout(60 * time.Second),
		Started:      true,
	})
	if err != nil {
		tb.Fatalf("testutil: start valkey container: %v", err)
	}
	tb.Cleanup(func() {
		if err := ctr.Terminate(ctx); err != nil {
			tb.Errorf("testutil: terminate valkey container: %v", err)
		}
	})
	endpoint, err := ctr.PortEndpoint(ctx, "6379/tcp", "")
	if err != nil {
		tb.Fatalf("testutil: valkey endpoint: %v", err)
	}
	return endpoint
}
