// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"corbie.sh/natsauth"
	pgmigrations "corbie.sh/store/postgres/migrations"
	"corbie.sh/systemmail"
	"corbie.sh/telemetry/probes"
)

// serviceOTLPEndpoint receives a service command's telemetry when neither OTEL_EXPORTER_OTLP_ENDPOINT
// nor a signal-specific endpoint is set: the address Corbie's cmd/* exported to.
const serviceOTLPEndpoint = "localhost:4317"

// serviceShutdownTimeout bounds what a service command waits for after its context ends: flushing
// telemetry and stopping a probe server.
const serviceShutdownTimeout = 5 * time.Second

// verifyPostgresSchema checks the schema version a service command needs instead of migrating it:
// only corbie migrate writes the schema.
func verifyPostgresSchema(ctx context.Context, pool *pgxpool.Pool) error {
	db := stdlib.OpenDBFromPool(pool)
	defer func() { _ = db.Close() }()
	if err := pgmigrations.Verify(ctx, db); err != nil {
		return fmt.Errorf("postgres schema is not ready: %w", err)
	}
	return nil
}

// stopProbeServer closes a service command's readiness gate and shuts its probe server down.
func stopProbeServer(ctx context.Context, logger *slog.Logger, ready *probes.ReadyFlag, server *probes.Server) {
	ready.SetReady(false)
	shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serviceShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutCtx); err != nil {
		logger.Error("failed to stop probe server", "err", err)
	}
}

// CoreOptions are the extension points the cloud binary supplies. A zero value is exactly Core().
type CoreOptions struct {
	// ControlPlane adds cloud routes, error tables, and a workspace lifecycle.
	ControlPlane ControlPlaneExtension
	// RegisterSystemMail adds cloud-owned templates to the scheduler's catalog.
	RegisterSystemMail func(*systemmail.Catalog) error
	// NATSUsers adds the binary's own bus users to the nats bootstrap job's table.
	NATSUsers []natsauth.ServiceUser
}

// Core returns the subcommands of the core binary. Each service task adds its command here as it
// lands (ARCHITECTURE.md, "Services"); the cloud binary includes all of them.
func Core() []Command {
	return CoreWithOptions(CoreOptions{})
}

// CoreWith returns core's subcommands with the control-plane command extended by ext. A nil ext is
// exactly Core(): the control plane serves core's routes and lifecycle alone. The extension adds its
// own mounts, error tables, and workspace lifecycle without core naming any of them.
func CoreWith(ext ControlPlaneExtension) []Command {
	return CoreWithOptions(CoreOptions{ControlPlane: ext})
}

// CoreWithOptions returns core's subcommands with the supplied extension points.
func CoreWithOptions(opts CoreOptions) []Command {
	return []Command{
		archiveCommand(),
		connectedAppsCommand(),
		controlPlaneCommand(opts.ControlPlane),
		devSinkCommand(),
		edgeCommand(),
		feedbackCommand(),
		ledgerWriterCommand(),
		migrateCommand(),
		mtaCommand(),
		natscalloutCommand(),
		natsCommand(opts.NATSUsers),
		outcomesCommand(),
		platformAdminCommand(),
		rawMessageCommand(),
		schedulerCommand(opts.RegisterSystemMail),
		submissionCommand(),
		versionCommand(),
		webhooksCommand(),
	}
}
