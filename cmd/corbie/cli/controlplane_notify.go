// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/telemetry/probes"
)

// notifyConvergeInterval is how often the control plane converges the listeners' notification
// consumers. Enabling a listener creates its consumer at once; the pass repairs a consumer the
// server lost and removes one a failed delete left behind, so a longer interval is enough.
const notifyConvergeInterval = time.Minute

// openClientTier connects to the client NATS tier when one is configured. Clients read their
// notifications from the tier's mirror of CLIENT_NOTIFY, so the per-listener consumers have to be
// created there; the control plane uses the tier identity scoped to that stream.
func (a *controlPlaneApp) openClientTier(ctx context.Context, cfg *config.App) error {
	if !cfg.NATSTier.Configured() {
		return nil
	}
	tierCfg, err := config.ResolveNATSTierSecrets(ctx, a.provider, controlPlaneService, cfg.NATSTier)
	if err != nil {
		return fmt.Errorf("resolve nats client tier secrets: %w", err)
	}
	if a.tier, err = bus.Connect(tierCfg.ConnectionConfig(cfg.Env)); err != nil {
		return fmt.Errorf("connect to nats client tier: %w", err)
	}
	return nil
}

// notifyConsumers returns the manager for the per-listener consumers clients read: the client
// tier's when one is configured, otherwise the hub's.
func (a *controlPlaneApp) notifyConsumers() (*bus.NotificationConsumers, error) {
	if a.tier != nil {
		return bus.NewNotificationConsumers(a.tier.JetStream())
	}
	return bus.NewNotificationConsumers(a.bus.JetStream())
}

// tierReadiness is the client tier's readiness check, when a tier is configured.
func (a *controlPlaneApp) tierReadiness() []probes.Check {
	if a.tier == nil {
		return nil
	}
	return []probes.Check{probes.Named("nats_client_tier", func(context.Context) error {
		if !a.tier.IsConnected() {
			return errors.New("nats client tier is not connected")
		}
		return nil
	})}
}

// runNotifyConvergence converges the listeners' notification consumers at start and then every
// notifyConvergeInterval until the context ends. A failed pass is logged and retried on the next
// tick: a tier that is down, or whose mirror has not been bootstrapped, delays the repair but never
// stops serving.
func (a *controlPlaneApp) runNotifyConvergence(ctx context.Context) error {
	ticker := time.NewTicker(notifyConvergeInterval)
	defer ticker.Stop()
	for {
		a.convergeNotifyConsumers(ctx)
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
}

// convergeNotifyConsumers makes one pass: the consumers clients read first, then, with a client
// tier, removing the per-listener consumers earlier versions left on the hub, where no client reads
// them. The two steps are independent, so a failed hub sweep never holds back the first.
func (a *controlPlaneApp) convergeNotifyConsumers(ctx context.Context) {
	summary, err := a.listeners.ConvergeNotificationConsumers(ctx)
	if err != nil && ctx.Err() == nil {
		a.logger.WarnContext(ctx, "converge notification consumers failed; retrying on the next pass", "summary", summary, "err", err)
	} else {
		a.logger.DebugContext(ctx, "converged notification consumers", "summary", summary)
	}
	a.sweepHubNotifyConsumers(ctx)
}

// sweepHubNotifyConsumers removes the per-listener consumers from the hub when they belong on the
// client tier. Without a tier there is nothing to sweep.
func (a *controlPlaneApp) sweepHubNotifyConsumers(ctx context.Context) {
	if a.tier == nil {
		return
	}
	hub, err := bus.NewNotificationConsumers(a.bus.JetStream())
	if err != nil {
		a.logger.ErrorContext(ctx, "open hub notification consumers failed", "err", err)
		return
	}
	removed, err := hub.RemoveListenerConsumers(ctx)
	if err != nil {
		a.logger.WarnContext(ctx, "remove hub notification consumers failed; retrying on the next pass", "removed", removed, "err", err)
		return
	}
	if removed > 0 {
		a.logger.InfoContext(ctx, "removed notification consumers from the hub", "removed", removed)
	}
}

// closeBus closes the client tier connection, then the hub's.
func (a *controlPlaneApp) closeBus() {
	if a.tier != nil {
		a.tier.Close()
	}
	if a.bus != nil {
		a.bus.Close()
	}
}
