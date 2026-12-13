// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package spooltest is an in-memory spool for tests of the services that accept mail.
package spooltest

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"sync"

	"corbie.sh/store/spool"
)

// Spool keeps stored messages in memory. It implements accept.Spool, and is safe for concurrent
// use.
type Spool struct {
	mu      sync.Mutex
	objects map[string][]byte
}

// PutFile stores the file at path under key.
func (s *Spool) PutFile(_ context.Context, key, path string) (spool.Object, error) {
	data, err := os.ReadFile(path) //nolint:gosec // a test stores the scratch file it was handed.
	if err != nil {
		return spool.Object{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.objects == nil {
		s.objects = make(map[string][]byte)
	}
	s.objects[key] = data
	digest := sha256.Sum256(data)
	return spool.Object{Key: key, Size: int64(len(data)), SHA256: digest[:]}, nil
}

// Get returns the message stored under key.
func (s *Spool) Get(key string) ([]byte, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	data, ok := s.objects[key]
	return data, ok
}

// Len returns how many messages are stored.
func (s *Spool) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.objects)
}

// Reader reads the spool's messages as *spool.Spool does, for the services that read mail.
type Reader struct{ spool *Spool }

// Reader returns a reader of the spool's messages.
func (s *Spool) Reader() Reader { return Reader{spool: s} }

// Stat describes the message stored under key, or returns spool.ErrNotFound.
func (r Reader) Stat(_ context.Context, key string) (spool.Object, error) {
	data, ok := r.spool.Get(key)
	if !ok {
		return spool.Object{}, fmt.Errorf("%w: %s", spool.ErrNotFound, key)
	}
	digest := sha256.Sum256(data)
	return spool.Object{Key: key, Size: int64(len(data)), SHA256: digest[:]}, nil
}

// Get writes the message stored under key to w and returns its description, or spool.ErrNotFound.
func (r Reader) Get(_ context.Context, key string, w io.Writer) (spool.Object, error) {
	data, ok := r.spool.Get(key)
	if !ok {
		return spool.Object{}, fmt.Errorf("%w: %s", spool.ErrNotFound, key)
	}
	if _, err := w.Write(data); err != nil {
		return spool.Object{}, err
	}
	digest := sha256.Sum256(data)
	return spool.Object{Key: key, Size: int64(len(data)), SHA256: digest[:]}, nil
}
