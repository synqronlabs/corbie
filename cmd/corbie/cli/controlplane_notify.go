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
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/webhooksub"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry/probes"
)

// notifyConvergeInterval is how often the control plane converges the listeners' notification
// consumers and the webhook subscriptions' consumers. Enabling a listener or creating a
// subscription creates its consumer at once; the pass repairs a consumer the server lost and
// removes one a failed delete left behind, so a longer interval is enough.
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

// convergeNotifyConsumers makes one pass: the consumers clients read; the webhook subscriptions'
// consumers on the hub, which the webhooks service reads; then, with a client tier, removing the
// per-listener consumers earlier versions left on the hub, where no client reads them. The steps
// are independent, so a failure in one never holds back the others.
func (a *controlPlaneApp) convergeNotifyConsumers(ctx context.Context) {
	summary, err := a.listeners.ConvergeNotificationConsumers(ctx)
	if err != nil && ctx.Err() == nil {
		a.logger.WarnContext(ctx, "converge notification consumers failed; retrying on the next pass", "summary", summary, "err", err)
	} else {
		a.logger.DebugContext(ctx, "converged notification consumers", "summary", summary)
	}
	subs, err := a.subscriptions.ConvergeConsumers(ctx)
	if err != nil && ctx.Err() == nil {
		a.logger.WarnContext(ctx, "converge webhook subscription consumers failed; retrying on the next pass", "summary", subs, "err", err)
	} else {
		a.logger.DebugContext(ctx, "converged webhook subscription consumers", "summary", subs)
	}
	a.sweepHubNotifyConsumers(ctx)
}

// openWebhookSubscriptions builds the webhook subscription resource. Its consumers live on the
// hub's CLIENT_NOTIFY, where the webhooks service reads them, whether or not there is a client
// tier.
func (a *controlPlaneApp) openWebhookSubscriptions() (*webhooksub.Service, error) {
	hub, err := bus.NewNotificationConsumers(a.bus.JetStream())
	if err != nil {
		return nil, fmt.Errorf("open subscription consumers: %w", err)
	}
	tx, err := api.NewTxRunner(a.pool)
	if err != nil {
		return nil, err
	}
	svc, err := webhooksub.NewService(webhooksub.Options{
		Store: db.New(a.pool), Tx: tx, Consumers: hub, Logger: a.logger,
	})
	if err != nil {
		return nil, fmt.Errorf("build webhook subscription resource: %w", err)
	}
	return svc, nil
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
