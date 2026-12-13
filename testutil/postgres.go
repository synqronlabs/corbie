// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package testutil

import (
	"context"
	"fmt"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"

	"corbie.sh/store/postgres/migrations"
)

// NewPostgresPool spins up a postgres:18-alpine container, runs goose
// migrations from the embedded FS, and returns a ready *pgxpool.Pool.
// The container is torn down automatically when the test finishes.
func NewPostgresPool(tb testing.TB) *pgxpool.Pool {
	tb.Helper()
	ctx := context.Background()
	port := freeTCPPort(tb)

	ctr, err := testcontainers.GenericContainer(ctx, testcontainers.GenericContainerRequest{
		Image:       "postgres:18-alpine",
		NetworkMode: "host",
		Env: map[string]string{
			"POSTGRES_USER":     "test",
			"POSTGRES_PASSWORD": "test",
			"POSTGRES_DB":       "testdb",
		},
		Cmd: []string{"postgres", "-c", "port=" + strconv.Itoa(port)},
		WaitingFor: wait.ForLog("database system is ready to accept connections").
			WithOccurrence(2).
			WithStartupTimeout(30 * time.Second),
		Started: true,
	})
	if err != nil {
		tb.Fatalf("testutil: start postgres container: %v", err)
	}
	tb.Cleanup(func() {
		if err := ctr.Terminate(ctx); err != nil {
			tb.Errorf("testutil: terminate postgres container: %v", err)
		}
	})

	dsn := fmt.Sprintf("postgres://test:test@127.0.0.1:%d/testdb?sslmode=disable&connect_timeout=5", port)

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		tb.Fatalf("testutil: create pgx pool: %v", err)
	}
	tb.Cleanup(pool.Close)
	pingCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := pool.Ping(pingCtx); err != nil {
		tb.Fatalf("testutil: ping postgres: %v", err)
	}

	// Run migrations via goose using the embedded SQL files.
	migDB := stdlib.OpenDBFromPool(pool)
	if err := migrations.Up(ctx, migDB); err != nil {
		if closeErr := migDB.Close(); closeErr != nil {
			tb.Errorf("testutil: close migration db handle: %v", closeErr)
		}
		tb.Fatalf("testutil: run migrations: %v", err)
	}
	if err := migDB.Close(); err != nil {
		tb.Fatalf("testutil: close migration db handle: %v", err)
	}

	return pool
}

func freeTCPPort(tb testing.TB) int {
	tb.Helper()

	listener, err := (&net.ListenConfig{}).Listen(tb.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		tb.Fatalf("testutil: allocate postgres port: %v", err)
	}
	defer func() {
		if err := listener.Close(); err != nil {
			tb.Errorf("testutil: close postgres port listener: %v", err)
		}
	}()

	_, portString, err := net.SplitHostPort(listener.Addr().String())
	if err != nil {
		tb.Fatalf("testutil: parse postgres port: %v", err)
	}
	port, err := strconv.Atoi(portString)
	if err != nil {
		tb.Fatalf("testutil: parse postgres port: %v", err)
	}
	return port
}
