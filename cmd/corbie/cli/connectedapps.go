// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"corbie.sh/config"
	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/connectedapp"
	db "corbie.sh/store/postgres/gen"
)

func connectedAppsCommand() Command {
	return Command{
		Name:    "connected-apps",
		Summary: "register, list, and suspend connected apps (operators only)",
		Run:     runConnectedApps,
	}
}

// runConnectedApps is the operator's registration path for connected apps.
// Registering is deliberately not an API operation: only an operator decides
// which apps may ask a workspace for permissions.
func runConnectedApps(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet("connected-apps", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	command, rest := "", []string(nil)
	if fs.NArg() > 0 {
		command, rest = fs.Arg(0), fs.Args()[1:]
	}
	switch command {
	case "add":
		return runConnectedAppsAdd(ctx, env, rest)
	case "list":
		return runConnectedAppsList(ctx, env)
	case "suspend":
		return runConnectedAppsSuspend(ctx, env, rest)
	default:
		return fmt.Errorf("%w: connected-apps add|list|suspend", ErrUsage)
	}
}

func runConnectedAppsAdd(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet("connected-apps add", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	name := fs.String("name", "", "display name shown on the consent screen")
	clientID := fs.String("client-id", "", "public client ID; generated when empty")
	homepage := fs.String("homepage", "", "the app's homepage URL")
	scopes := fs.String("scopes", "", "comma-separated scopes the app may request")
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("%w: connected-apps add takes flags only", ErrUsage)
	}
	svc, closePool, err := openConnectedAppService(ctx)
	if err != nil {
		return err
	}
	defer closePool()

	app, err := svc.RegisterClient(ctx, *clientID, *name, *homepage, splitScopes(*scopes))
	if err != nil {
		return err
	}
	env.printf("client_id: %s\n", app.ClientID)
	env.printf("name: %s\n", app.DisplayName)
	env.printf("scopes: %s\n", strings.Join(app.Scopes, ","))
	return nil
}

func runConnectedAppsList(ctx context.Context, env Env) error {
	svc, closePool, err := openConnectedAppService(ctx)
	if err != nil {
		return err
	}
	defer closePool()
	apps, err := svc.Clients(ctx)
	if err != nil {
		return err
	}
	for _, app := range apps {
		env.printf("%s\t%s\t%s\t%s\n", app.ClientID, app.Status, app.DisplayName, strings.Join(app.Scopes, ","))
	}
	return nil
}

func runConnectedAppsSuspend(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet("connected-apps suspend", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("%w: connected-apps suspend <client_id>", ErrUsage)
	}
	svc, closePool, err := openConnectedAppService(ctx)
	if err != nil {
		return err
	}
	defer closePool()
	if err := svc.SuspendClient(ctx, fs.Arg(0)); err != nil {
		return err
	}
	env.printf("suspended %s\n", fs.Arg(0))
	return nil
}

// openConnectedAppService opens a pool with the migrate command's database
// credentials, the operator path that already exists for schema work.
func openConnectedAppService(ctx context.Context) (*connectedapp.Service, func(), error) {
	boot, err := config.LoadBootstrap()
	if err != nil {
		return nil, nil, err
	}
	cfg, err := config.Load(ctx, "")
	if err != nil {
		return nil, nil, err
	}
	provider, err := config.NewRuntimeSecretProvider(ctx, boot)
	if err != nil {
		return nil, nil, fmt.Errorf("open secret provider: %w", err)
	}
	pool, err := openMigratePool(ctx, provider, cfg.DB)
	if err != nil {
		return nil, nil, err
	}
	tx, err := api.NewTxRunner(pool)
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	// Only the client catalog is touched here; token encryption is the server's.
	svc, err := connectedapp.NewService(connectedapp.Options{Store: db.New(pool), Tx: tx, Crypto: noEncryption{}})
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	return svc, pool.Close, nil
}

// noEncryption stands in for the token encryption a registration command never
// uses. It refuses if anything ever asks.
type noEncryption struct{}

func (noEncryption) Encrypt(string) (string, error) {
	return "", errors.New("connected apps: registration does not encrypt tokens")
}

func (noEncryption) Decrypt(string) (string, error) {
	return "", errors.New("connected apps: registration does not decrypt tokens")
}

func splitScopes(raw string) []string {
	var scopes []string
	for _, scope := range strings.Split(raw, ",") {
		if scope = strings.TrimSpace(scope); scope != "" {
			scopes = append(scopes, scope)
		}
	}
	return scopes
}
