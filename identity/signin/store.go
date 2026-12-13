// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package signin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/valkey-io/valkey-go"
)

// ErrMissing is a state or code the store does not hold: never issued, expired, or already used.
var ErrMissing = errors.New("signin: not found")

// Store keeps short-lived sign-in state, each entry readable once.
type Store interface {
	// Put keeps value under key until ttl passes.
	Put(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Take returns the value and removes it in one step, so a key is used at most once.
	Take(ctx context.Context, key string) ([]byte, error)
}

// ValkeyStore is a Store in Valkey (decided with the operator on 2026-11-30). Keys are hashed, so
// the store never holds a state or code that would redeem anything.
type ValkeyStore struct {
	client valkey.Client
	prefix string
}

// NewValkeyStore returns a Store over the client with keys under prefix.
func NewValkeyStore(client valkey.Client, prefix string) (*ValkeyStore, error) {
	if client == nil {
		return nil, errors.New("signin: a Valkey client is required")
	}
	return &ValkeyStore{client: client, prefix: prefix}, nil
}

// Put keeps value under the hashed key until ttl passes.
func (s *ValkeyStore) Put(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	cmd := s.client.B().Set().Key(s.key(key)).Value(valkey.BinaryString(value)).Nx().Px(ttl).Build()
	if err := s.client.Do(ctx, cmd).Error(); err != nil {
		return fmt.Errorf("signin: store: %w", err)
	}
	return nil
}

// Take returns and deletes the value under the hashed key with GETDEL.
func (s *ValkeyStore) Take(ctx context.Context, key string) ([]byte, error) {
	value, err := s.client.Do(ctx, s.client.B().Getdel().Key(s.key(key)).Build()).AsBytes()
	if valkey.IsValkeyNil(err) {
		return nil, ErrMissing
	}
	if err != nil {
		return nil, fmt.Errorf("signin: read: %w", err)
	}
	return value, nil
}

func (s *ValkeyStore) key(key string) string {
	sum := sha256.Sum256([]byte(key))
	return s.prefix + hex.EncodeToString(sum[:])
}
