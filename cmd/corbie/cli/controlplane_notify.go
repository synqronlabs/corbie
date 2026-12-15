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

// notifyRestoreRetry is how long the control plane waits before it retries a failed restore of
// the listeners' notification consumers.
const notifyRestoreRetry = 30 * time.Second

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

// runNotifyRestore brings the listeners' notification consumers in line with their settings, then
// returns. It retries until it succeeds or the context ends: a tier that is down at start, or
// whose mirror bootstrap has not run yet, delays the repair but never stops serving.
func (a *controlPlaneApp) runNotifyRestore(ctx context.Context) error {
	for {
		if a.restoreNotifyConsumers(ctx) {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(notifyRestoreRetry):
		}
	}
}

// restoreNotifyConsumers makes one attempt and reports whether it completed. It ensures every
// enabled listener's consumer first, since that is what clients need, and then, with a client tier,
// removes the per-listener consumers earlier versions left on the hub, where no client reads them.
// The two steps are independent: a failed hub sweep never holds back the restore.
func (a *controlPlaneApp) restoreNotifyConsumers(ctx context.Context) bool {
	restored := true
	ensured, err := a.listeners.RestoreNotificationConsumers(ctx)
	if err != nil {
		a.logger.WarnContext(ctx, "restore notification consumers failed; retrying", "ensured", ensured, "err", err)
		restored = false
	} else {
		a.logger.InfoContext(ctx, "restored notification consumers", "ensured", ensured)
	}
	return a.sweepHubNotifyConsumers(ctx) && restored
}

// sweepHubNotifyConsumers removes the per-listener consumers from the hub when they belong on the
// client tier, and reports whether it completed. Without a tier there is nothing to sweep.
func (a *controlPlaneApp) sweepHubNotifyConsumers(ctx context.Context) bool {
	if a.tier == nil {
		return true
	}
	hub, err := bus.NewNotificationConsumers(a.bus.JetStream())
	if err != nil {
		a.logger.ErrorContext(ctx, "open hub notification consumers failed", "err", err)
		return false
	}
	removed, err := hub.RemoveListenerConsumers(ctx)
	if err != nil {
		a.logger.WarnContext(ctx, "remove hub notification consumers failed; retrying", "removed", removed, "err", err)
		return false
	}
	if removed > 0 {
		a.logger.InfoContext(ctx, "removed notification consumers from the hub", "removed", removed)
	}
	return true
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
