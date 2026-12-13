// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package etcd provides a small, shared wrapper around the etcd v3 client.
package etcd

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"os"
	"strings"
	"time"

	clientv3 "go.etcd.io/etcd/client/v3"
)

// Config contains the connection settings needed to create an etcd client.
type Config struct {
	Endpoints   []string
	Username    string
	Password    string
	DialTimeout time.Duration
	TLS         TLSConfig
	// HealthPrefix is the key range Health reads to prove the endpoint is
	// reachable and the client is authorized for its own keyspace. Set it to
	// the directory prefix the service owns (for example /skydns/). It is
	// required when etcd RBAC is on: the Maintenance/Status RPC that would
	// otherwise be used is reserved for the root role, so a key-scoped client
	// is refused with "permission denied" and can never become ready.
	HealthPrefix string
}

// TLSConfig contains optional mTLS settings for the etcd client.
type TLSConfig struct {
	CertFile string
	KeyFile  string
	CAFile   string
}

// Client wraps the official etcd v3 client with the operations Corbie services
// should share. Callers should depend on Store where possible.
type Client struct {
	cli          *clientv3.Client
	healthPrefix string
}

// Store is the etcd operation surface used by higher-level projection packages.
type Store interface {
	Put(ctx context.Context, key, value string) error
	Delete(ctx context.Context, key string) error
	DeletePrefix(ctx context.Context, prefix string) error
	ListPrefix(ctx context.Context, prefix string) ([]Entry, error)
	Apply(ctx context.Context, ops []Op) error
	PutIfRevision(ctx context.Context, key, value string, expectedRevision int64) (bool, error)
}

// Entry is one key/value pair returned by a prefix lookup.
type Entry struct {
	Key   string
	Value string
}

// Op is one atomic write or delete operation.
type Op struct {
	Type  OpType
	Key   string
	Value string
}

// OpType identifies the operation to perform in an Apply batch.
type OpType string

// Batch operation types applied atomically by etcdstore.Apply.
const (
	OpPut          OpType = "put"
	OpDelete       OpType = "delete"
	OpDeletePrefix OpType = "delete_prefix"
)

// New creates a connected etcd client. The caller must call Close.
func New(cfg Config) (*Client, error) {
	cfg = normalizeConfig(cfg)
	if len(cfg.Endpoints) == 0 {
		return nil, fmt.Errorf("etcdstore: endpoints must not be empty")
	}

	tlsConfig, err := loadTLSConfig(cfg.TLS)
	if err != nil {
		return nil, err
	}

	cli, err := clientv3.New(clientv3.Config{
		Endpoints:   cfg.Endpoints,
		Username:    cfg.Username,
		Password:    cfg.Password,
		DialTimeout: cfg.DialTimeout,
		TLS:         tlsConfig,
	})
	if err != nil {
		return nil, fmt.Errorf("etcdstore: connect: %w", err)
	}

	return &Client{cli: cli, healthPrefix: cfg.HealthPrefix}, nil
}

// Close releases etcd client resources.
func (c *Client) Close() error {
	if c == nil || c.cli == nil {
		return nil
	}
	return c.cli.Close()
}

// RawClient returns the underlying etcd client for advanced use in tests or
// one-off migrations. Production code should prefer the wrapper methods.
func (c *Client) RawClient() *clientv3.Client {
	return c.cli
}

// Health checks that etcd answers and that the client can use its keyspace.
//
// When HealthPrefix is set it performs a one-key range read, which proves both
// connectivity and authorization. Maintenance/Status is only used when no
// keyspace is configured, because that RPC requires the root role under etcd
// RBAC and a key-scoped client would otherwise never report healthy.
func (c *Client) Health(ctx context.Context) error {
	if c == nil || c.cli == nil {
		return fmt.Errorf("etcdstore: client is nil")
	}
	if c.healthPrefix != "" {
		if _, err := c.cli.Get(ctx, c.healthPrefix, clientv3.WithPrefix(), clientv3.WithLimit(1)); err != nil {
			return fmt.Errorf("etcdstore: health read %q: %w", c.healthPrefix, err)
		}
		return nil
	}
	var lastErr error
	for _, endpoint := range c.cli.Endpoints() {
		if _, err := c.cli.Status(ctx, endpoint); err == nil {
			return nil
		} else {
			lastErr = err
		}
	}
	return fmt.Errorf("etcdstore: no healthy endpoint: %w", lastErr)
}

// Put writes one key.
func (c *Client) Put(ctx context.Context, key, value string) error {
	if _, err := c.cli.Put(ctx, key, value); err != nil {
		return fmt.Errorf("etcdstore: put %q: %w", key, err)
	}
	return nil
}

// Delete removes one key.
func (c *Client) Delete(ctx context.Context, key string) error {
	if _, err := c.cli.Delete(ctx, key); err != nil {
		return fmt.Errorf("etcdstore: delete %q: %w", key, err)
	}
	return nil
}

// DeletePrefix removes all keys with the given prefix.
func (c *Client) DeletePrefix(ctx context.Context, prefix string) error {
	if _, err := c.cli.Delete(ctx, prefix, clientv3.WithPrefix()); err != nil {
		return fmt.Errorf("etcdstore: delete prefix %q: %w", prefix, err)
	}
	return nil
}

// ListPrefix returns all entries below prefix in key order.
func (c *Client) ListPrefix(ctx context.Context, prefix string) ([]Entry, error) {
	resp, err := c.cli.Get(ctx, prefix, clientv3.WithPrefix(), clientv3.WithSort(clientv3.SortByKey, clientv3.SortAscend))
	if err != nil {
		return nil, fmt.Errorf("etcdstore: list prefix %q: %w", prefix, err)
	}
	entries := make([]Entry, 0, len(resp.Kvs))
	for _, kv := range resp.Kvs {
		entries = append(entries, Entry{Key: string(kv.GetKey()), Value: string(kv.GetValue())})
	}
	return entries, nil
}

// Apply commits all operations in one etcd transaction.
func (c *Client) Apply(ctx context.Context, ops []Op) error {
	if len(ops) == 0 {
		return nil
	}

	thenOps := make([]clientv3.Op, 0, len(ops))
	for _, op := range ops {
		switch op.Type {
		case OpPut:
			thenOps = append(thenOps, clientv3.OpPut(op.Key, op.Value))
		case OpDelete:
			thenOps = append(thenOps, clientv3.OpDelete(op.Key))
		case OpDeletePrefix:
			thenOps = append(thenOps, clientv3.OpDelete(op.Key, clientv3.WithPrefix()))
		default:
			return fmt.Errorf("etcdstore: unsupported op type %q", op.Type)
		}
	}

	if _, err := c.cli.Txn(ctx).Then(thenOps...).Commit(); err != nil {
		return fmt.Errorf("etcdstore: apply batch: %w", err)
	}
	return nil
}

// PutIfRevision updates key only when its current mod revision matches
// expectedRevision. Use expectedRevision=0 to create only when the key is absent.
func (c *Client) PutIfRevision(ctx context.Context, key, value string, expectedRevision int64) (bool, error) {
	resp, err := c.cli.Txn(ctx).
		If(clientv3.Compare(clientv3.ModRevision(key), "=", expectedRevision)).
		Then(clientv3.OpPut(key, value)).
		Commit()
	if err != nil {
		return false, fmt.Errorf("etcdstore: compare-and-put %q: %w", key, err)
	}
	return resp.Succeeded, nil
}

func normalizeConfig(cfg Config) Config {
	endpoints := make([]string, 0, len(cfg.Endpoints))
	for _, endpoint := range cfg.Endpoints {
		endpoint = strings.TrimSpace(endpoint)
		if endpoint != "" {
			endpoints = append(endpoints, endpoint)
		}
	}
	cfg.Endpoints = endpoints
	cfg.Username = strings.TrimSpace(cfg.Username)
	cfg.Password = strings.TrimSpace(cfg.Password)
	cfg.HealthPrefix = strings.TrimSpace(cfg.HealthPrefix)
	if cfg.HealthPrefix != "" {
		// A range read on /skydns is not covered by a grant on /skydns/, and
		// etcd refuses a request that is not entirely inside a granted range, so
		// normalize to the directory form the role is granted.
		if !strings.HasPrefix(cfg.HealthPrefix, "/") {
			cfg.HealthPrefix = "/" + cfg.HealthPrefix
		}
		cfg.HealthPrefix = strings.TrimRight(cfg.HealthPrefix, "/") + "/"
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = 5 * time.Second
	}
	return cfg
}

func loadTLSConfig(cfg TLSConfig) (*tls.Config, error) {
	cfg.CertFile = strings.TrimSpace(cfg.CertFile)
	cfg.KeyFile = strings.TrimSpace(cfg.KeyFile)
	cfg.CAFile = strings.TrimSpace(cfg.CAFile)
	if cfg.CertFile == "" && cfg.KeyFile == "" && cfg.CAFile == "" {
		return nil, nil
	}

	tlsConfig := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CertFile != "" || cfg.KeyFile != "" {
		if cfg.CertFile == "" || cfg.KeyFile == "" {
			return nil, fmt.Errorf("etcdstore: both TLS cert and key files must be set")
		}
		cert, err := tls.LoadX509KeyPair(cfg.CertFile, cfg.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("etcdstore: load client cert: %w", err)
		}
		tlsConfig.Certificates = []tls.Certificate{cert}
	}

	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("etcdstore: read CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if ok := pool.AppendCertsFromPEM(pem); !ok {
			return nil, fmt.Errorf("etcdstore: CA file contains no PEM certificates")
		}
		tlsConfig.RootCAs = pool
	}

	return tlsConfig, nil
}
