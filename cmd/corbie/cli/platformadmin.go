// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"

	"uuid"

	"github.com/jackc/pgx/v5/pgxpool"

	"corbie.sh/config"
	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

func platformAdminCommand() Command {
	return Command{
		Name:    "platform-admin",
		Summary: "grant or revoke a user's platform-administrator flag (operators only)",
		Run:     runPlatformAdmin,
	}
}

// runPlatformAdmin is the only path that changes is_platform_admin. It writes
// an audit row in the same transaction, and no API operation reaches it.
func runPlatformAdmin(ctx context.Context, env Env, args []string) error {
	fs := flag.NewFlagSet("platform-admin", flag.ContinueOnError)
	fs.SetOutput(env.Stderr)
	if err := ParseFlags(fs, args); err != nil {
		return err
	}
	action, rest := "", []string(nil)
	if fs.NArg() > 0 {
		action, rest = fs.Arg(0), fs.Args()[1:]
	}
	if len(rest) != 1 {
		return fmt.Errorf("%w: platform-admin grant|revoke <user_id>", ErrUsage)
	}
	userID, err := uuid.Parse(rest[0])
	if err != nil {
		return fmt.Errorf("%w: %q is not a user ID", ErrUsage, rest[0])
	}
	var enabled bool
	switch action {
	case "grant":
		enabled = true
	case "revoke":
		enabled = false
	default:
		return fmt.Errorf("%w: platform-admin grant|revoke <user_id>", ErrUsage)
	}

	pool, tx, err := openOperatorDatabase(ctx)
	if err != nil {
		return err
	}
	defer pool.Close()
	user, err := setPlatformAdmin(ctx, tx, userID, enabled)
	if err != nil {
		return fmt.Errorf("platform-admin: %w", err)
	}
	env.printf("%s %s (%s): platform administrator %s\n", action, user.ID, userEmail(user), enabledWord(enabled))
	return nil
}

// setPlatformAdmin flips the flag and records who did it, in one transaction.
func setPlatformAdmin(ctx context.Context, tx api.TxRunner, userID uuid.UUID, enabled bool) (db.User, error) {
	var user db.User
	err := tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		if user, err = q.SetUserPlatformAdmin(ctx, db.SetUserPlatformAdminParams{ID: userID, IsPlatformAdmin: enabled}); err != nil {
			return err
		}
		details, err := json.Marshal(map[string]any{"is_platform_admin": enabled})
		if err != nil {
			return err
		}
		resourceID := userID.String()
		_, err = q.CreateAuditLog(ctx, db.CreateAuditLogParams{
			ActorID:      "operator",
			ActorKind:    "system",
			Action:       "platform_admin." + enabledWord(enabled),
			ResourceType: "user",
			ResourceID:   &resourceID,
			Status:       "success",
			Details:      details,
		})
		return err
	})
	return user, err
}

func userEmail(user db.User) string {
	if user.Email == nil || *user.Email == "" {
		return user.DisplayName
	}
	return *user.Email
}

func enabledWord(enabled bool) string {
	if enabled {
		return "granted"
	}
	return "revoked"
}

// openOperatorDatabase opens a pool and transaction runner with the migrate
// command's credentials, the operator path that already exists for schema work.
func openOperatorDatabase(ctx context.Context) (*pgxpool.Pool, api.TxRunner, error) {
	cfg, provider, err := loadMigrateConfig(ctx)
	if err != nil {
		return nil, nil, err
	}
	pool, err := openMigratePool(ctx, provider, cfg.DB)
	_ = config.CloseSecretProvider(provider)
	if err != nil {
		return nil, nil, err
	}
	tx, err := api.NewTxRunner(pool)
	if err != nil {
		pool.Close()
		return nil, nil, err
	}
	return pool, tx, nil
}
