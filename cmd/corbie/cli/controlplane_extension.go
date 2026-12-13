// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/server"
	"corbie.sh/controlplane/tenant"
)

// ControlPlaneExtension lets another binary add its own control-plane features without core naming
// them (core/ARCHITECTURE.md, extension points 1 and 2). Core's binary passes nil: the command then
// serves core's routes and workspace lifecycle alone.
type ControlPlaneExtension interface {
	// Contribute runs after the command has opened config, secrets, the logger, the Postgres pool,
	// and the bus, and before core builds its workspace resource and HTTP server. Returning an error
	// fails startup.
	Contribute(ctx context.Context, deps ControlPlaneDeps) (ControlPlaneContributions, error)
}

// ControlPlaneDeps is what an extension builds its handlers from: the dependencies core has already
// opened. It carries only core dependencies; the extension owns what it adds.
type ControlPlaneDeps struct {
	Pool    *pgxpool.Pool
	Logger  *slog.Logger
	Config  *config.App
	Secrets config.SecretProvider
	Bus     *bus.Client
}

// ControlPlaneContributions is what an extension adds to core's control plane. Every field may be
// left zero: a nil Lifecycle keeps tenant.NopLifecycle, and nothing is mounted or mapped.
type ControlPlaneContributions struct {
	// Lifecycle receives workspace lifecycle changes. nil keeps tenant.NopLifecycle.
	Lifecycle tenant.Lifecycle
	// Mounts are extra routes with their own middleware chain.
	Mounts []server.Mount
	// ErrorTables are joined with core's own into the one error-to-problem mapping.
	ErrorTables [][]api.Mapping
}

// controlPlaneContributions asks the extension, when there is one, what to add. Keeping the nil
// check here makes core's own command and a nil extension identical.
func controlPlaneContributions(ctx context.Context, ext ControlPlaneExtension, deps ControlPlaneDeps) (ControlPlaneContributions, error) {
	if ext == nil {
		return ControlPlaneContributions{}, nil
	}
	contributions, err := ext.Contribute(ctx, deps)
	if err != nil {
		return ControlPlaneContributions{}, fmt.Errorf("extend control plane: %w", err)
	}
	return contributions, nil
}
