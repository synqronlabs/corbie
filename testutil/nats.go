// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package testutil

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	natsmod "github.com/testcontainers/testcontainers-go/modules/nats"
	"github.com/testcontainers/testcontainers-go/wait"

	"corbie.sh/bus"
)

// NewNATSClient is NewNATS without the server's URL.
func NewNATSClient(tb testing.TB) *bus.Client {
	tb.Helper()
	client, _ := NewNATS(tb)
	return client
}

// NewNATS spins up a nats:2.14.5-alpine container with JetStream enabled
// and returns a connected messaging.Client. The container runs with the
// production wire payload limit so stream bootstrap exercises the same
// max_payload contract as staging and production, and with an explicit file
// store budget: NATS otherwise sizes it from the host's free disk, and the
// development stream profile reserves more than a small CI host reports. The
// container is torn down automatically when the test finishes. It also returns
// the server's URL, for a test that opens connections of its own.
func NewNATS(tb testing.TB) (*bus.Client, string) {
	tb.Helper()
	ctx := context.Background()

	ctr, err := natsmod.Run(ctx, "nats:2.14.5-alpine",
		natsmod.WithConfigFile(strings.NewReader("max_payload: 2097152\njetstream {\n  max_file_store: 10GB\n}\n")),
		testcontainers.WithWaitStrategy(
			wait.ForLog("Server is ready").
				WithStartupTimeout(30*time.Second),
		),
	)
	if err != nil {
		tb.Fatalf("testutil: start nats container: %v", err)
	}
	tb.Cleanup(func() {
		if err := ctr.Terminate(ctx); err != nil {
			tb.Errorf("testutil: terminate nats container: %v", err)
		}
	})

	url, err := ctr.ConnectionString(ctx)
	if err != nil {
		tb.Fatalf("testutil: nats connection string: %v", err)
	}

	client, err := bus.New(url, 10*time.Second)
	if err != nil {
		tb.Fatalf("testutil: connect to nats: %v", err)
	}
	if err := client.BootstrapStreams(ctx); err != nil {
		client.Close()
		tb.Fatalf("testutil: bootstrap nats streams: %v", err)
	}
	tb.Cleanup(client.Close)

	return client, url
}
