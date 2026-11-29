// Package spooltest is an in-memory spool for tests of the services that accept mail.
package spooltest

import (
	"context"
	"crypto/sha256"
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
