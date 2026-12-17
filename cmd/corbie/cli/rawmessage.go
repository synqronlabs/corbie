// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"

	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/service/rawmessage"
	"corbie.sh/store/spool"
	"corbie.sh/telemetry"
)

// rawMessageService names the command when it reads its secrets.
const rawMessageService = "rawmessage"

func rawMessageCommand() Command {
	return Command{
		Name:    rawMessageService,
		Summary: "serve stored messages to clients holding a signed link",
		Run:     runRawMessage,
	}
}

// rawMessageApp is everything the command opens before it serves. close releases it newest first.
type rawMessageApp struct {
	logger    *slog.Logger
	vault     *config.ManagedVaultClient
	provider  config.SecretProvider
	telemetry *telemetry.Provider
	bus       *bus.Client
	service   *rawmessage.Service
}

func runRawMessage(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet(rawMessageService, flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: %s takes no arguments", ErrUsage, rawMessageService)
	}
	boot, err := config.LoadBootstrap()
	if err != nil {
		return fmt.Errorf("load bootstrap config: %w", err)
	}
	logger, err := telemetry.ConfigureDefaultLogger(env.Stdout, rawMessageService, boot.Env, boot.LogLevel)
	if err != nil {
		return fmt.Errorf("configure logger: %w", err)
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	app := &rawMessageApp{logger: logger}
	defer app.close(ctx)
	if err := app.connect(ctx, cfg, boot); err != nil {
		return err
	}
	logger.Info("starting", "service", rawMessageService)
	if err := app.service.ListenAndServe(ctx); err != nil {
		return fmt.Errorf("serve raw messages: %w", err)
	}
	logger.Info("shutting down", "service", rawMessageService)
	return nil
}

// connect opens Vault and the secret provider, resolves the NATS credentials and the link signing
// keys, then opens telemetry, the bus, the spool, and the service.
func (a *rawMessageApp) connect(ctx context.Context, cfg *config.App, boot *config.Bootstrap) error {
	var err error
	if a.vault, err = config.NewManagedVaultClient(ctx, boot); err != nil {
		return fmt.Errorf("open vault client: %w", err)
	}
	if a.provider, err = config.NewRuntimeSecretProviderWithVaultClient(ctx, boot, a.vault.Client()); err != nil {
		return fmt.Errorf("open secret provider: %w", err)
	}
	if cfg.NATS, err = config.ResolveNATSSecrets(ctx, a.provider, rawMessageService, cfg.NATS); err != nil {
		return fmt.Errorf("resolve nats secrets: %w", err)
	}
	if cfg.RawMessage.Signing, err = config.ResolveHMACKeyRingSecrets(ctx, a.provider, rawMessageService, "raw_message.signing", cfg.RawMessage.Signing); err != nil {
		return fmt.Errorf("resolve raw message signing secrets: %w", err)
	}
	if a.telemetry, err = telemetry.Init(ctx, rawMessageService, boot.Env, serviceOTLPEndpoint, telemetry.WithServiceVersion(Version())); err != nil {
		return fmt.Errorf("init telemetry: %w", err)
	}
	if a.bus, err = bus.Connect(cfg.NATS.ConnectionConfig(cfg.Env)); err != nil {
		return fmt.Errorf("connect to nats: %w", err)
	}
	store, err := spool.Open(ctx, a.bus.JetStream())
	if err != nil {
		return fmt.Errorf("open spool: %w", err)
	}
	a.service, err = rawmessage.New(rawmessage.Options{
		Config: cfg.RawMessage, Env: cfg.Env, Logger: a.logger, Messages: store,
		ReadinessCheck: func(context.Context) error {
			if !a.bus.IsConnected() {
				return errors.New("nats is not connected")
			}
			return nil
		},
	})
	return err
}

// close releases what connect opened, newest first.
func (a *rawMessageApp) close(ctx context.Context) {
	if a.bus != nil {
		a.bus.Close()
	}
	if a.telemetry != nil {
		shutCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), serviceShutdownTimeout)
		defer cancel()
		if err := a.telemetry.Shutdown(shutCtx); err != nil {
			a.logger.Error("telemetry shutdown error", "err", err)
		}
	}
	if a.provider != nil {
		if err := config.CloseSecretProvider(a.provider); err != nil {
			a.logger.Error("failed to close runtime secret provider", "err", err)
		}
	}
	if a.vault != nil {
		if err := a.vault.Close(); err != nil {
			a.logger.Error("failed to close vault client", "err", err)
		}
	}
}
