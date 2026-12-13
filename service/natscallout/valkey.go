// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/valkey-io/valkey-go"

	"corbie.sh/ratelimit"
)

// ValkeyOptions configures the shared budget backend.
type ValkeyOptions struct {
	Addresses       []string
	Username        string
	Password        string
	DB              int
	KeyPrefix       string
	HashTag         string
	TLSCAFile       string
	TLSServerName   string
	ConnectTimeout  time.Duration
	ClientName      string
	ForceSingleNode bool
}

// ValkeyLockouts is the shared, cross-process budget. The failure counter uses
// the repository limiter keyed by credential username, so a credential that is being
// guessed at is throttled across all callout replicas; the lock is a plain key
// with a TTL.
type ValkeyLockouts struct {
	limiter ratelimit.Limiter
	client  valkey.Client
	prefix  string
	policy  LockoutPolicy
}

// NewValkeyLockouts connects the shared budget backend. Limiter and lock state
// live in Valkey, never in this process, so a restart cannot clear a lock.
func NewValkeyLockouts(ctx context.Context, opts ValkeyOptions, policy LockoutPolicy) (*ValkeyLockouts, error) {
	if err := policy.validate(); err != nil {
		return nil, err
	}
	if len(opts.Addresses) == 0 {
		return nil, fmt.Errorf("nats auth callout: valkey addresses are required")
	}

	tlsConfig, err := ratelimit.ValkeyTLSConfig(opts.TLSCAFile, opts.TLSServerName)
	if err != nil {
		return nil, fmt.Errorf("nats auth callout: valkey tls: %w", err)
	}
	clientName := opts.ClientName
	if clientName == "" {
		clientName = "corbie-nats-auth-callout"
	}
	timeout := opts.ConnectTimeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}

	client, err := valkey.NewClient(valkey.ClientOption{
		InitAddress:       opts.Addresses,
		Username:          opts.Username,
		Password:          opts.Password,
		SelectDB:          opts.DB,
		ClientName:        clientName,
		Dialer:            net.Dialer{Timeout: timeout},
		DisableCache:      true,
		ForceSingleClient: opts.ForceSingleNode,
		TLSConfig:         tlsConfig,
	})
	if err != nil {
		return nil, fmt.Errorf("nats auth callout: valkey client: %w", err)
	}

	limiter, err := ratelimit.NewValkeyLimiter(ctx, ratelimit.ValkeyOptions{
		Addresses:         opts.Addresses,
		Username:          opts.Username,
		Password:          opts.Password,
		DB:                opts.DB,
		KeyPrefix:         opts.KeyPrefix,
		HashTag:           opts.HashTag,
		ClientName:        clientName,
		ConnectTimeout:    timeout,
		ForceSingleClient: opts.ForceSingleNode,
		TLSCAFile:         opts.TLSCAFile,
		TLSServerName:     opts.TLSServerName,
	})
	if err != nil {
		client.Close()
		return nil, fmt.Errorf("nats auth callout: valkey limiter: %w", err)
	}

	budget := &ValkeyLockouts{
		limiter: limiter,
		client:  client,
		prefix:  strings.Trim(strings.TrimSpace(opts.KeyPrefix), ":"),
		policy:  policy,
	}
	if err := budget.Ping(ctx); err != nil {
		budget.Close()
		return nil, err
	}
	return budget, nil
}

// Locked implements Lockouts.
func (v *ValkeyLockouts) Locked(ctx context.Context, keyPrefix string) (bool, error) {
	if v == nil || v.client == nil {
		return false, fmt.Errorf("nats auth callout: valkey budget is not configured")
	}
	count, err := v.client.Do(ctx, v.client.B().Exists().Key(v.key(CredentialKey(keyPrefix, AuthLockKind))).Build()).AsInt64()
	if err != nil {
		return false, fmt.Errorf("nats auth callout: check credential lock: %w", err)
	}
	return count > 0, nil
}

// RecordFailure implements Lockouts. A backend error is reported, never treated
// as an allow: the caller must refuse the connection when the budget is
// unavailable rather than degrade to unlimited attempts.
func (v *ValkeyLockouts) RecordFailure(ctx context.Context, keyPrefix string) (bool, error) {
	if v == nil || v.limiter == nil || v.client == nil {
		return false, fmt.Errorf("nats auth callout: valkey budget is not configured")
	}
	_, err := v.limiter.Reserve(ctx, []ratelimit.Bucket{{
		Key:           CredentialKey(keyPrefix, AuthFailureKind),
		RatePerMinute: v.policy.RatePerMinute,
		Burst:         v.policy.Burst,
		TokenCost:     1,
	}})
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, ratelimit.ErrLimited) {
		return false, fmt.Errorf("nats auth callout: record failed authentication: %w", err)
	}

	lockKey := v.key(CredentialKey(keyPrefix, AuthLockKind))
	if setErr := v.client.Do(ctx, v.client.B().Set().Key(lockKey).Value("1").Px(v.policy.LockoutDuration).Build()).Error(); setErr != nil {
		return false, fmt.Errorf("nats auth callout: lock credential: %w", setErr)
	}
	return true, nil
}

// Ping verifies the budget backend is reachable.
func (v *ValkeyLockouts) Ping(ctx context.Context) error {
	if v == nil || v.client == nil {
		return fmt.Errorf("nats auth callout: valkey budget is not configured")
	}
	return v.client.Do(ctx, v.client.B().Ping().Build()).Error()
}

// Close releases the backend connections.
func (v *ValkeyLockouts) Close() {
	if v == nil {
		return
	}
	if v.client != nil {
		v.client.Close()
	}
}

// key applies the configured prefix to a shared budget key.
func (v *ValkeyLockouts) key(key string) string {
	if v.prefix == "" {
		return key
	}
	return v.prefix + ":" + key
}
