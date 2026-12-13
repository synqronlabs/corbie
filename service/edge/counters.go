// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"time"
)

// The agent counts each IP's sends per UTC day in memory and writes the counts to a local file
// every few seconds, so a restarted agent resumes today's count instead of starting it again
// (core/docs/design/delivery.md, "Warmup and throttling").

// countersFile is the counters' file name in the agent's data directory.
const countersFile = "sent-today.json"

// Counters persists each IP's sends for today.
type Counters struct {
	path string
}

// NewCounters returns counters kept in dataDir.
func NewCounters(dataDir string) (*Counters, error) {
	if dataDir == "" {
		return nil, errors.New("edge: counters need a data directory")
	}
	return &Counters{path: filepath.Join(dataDir, countersFile)}, nil
}

type countersRecord struct {
	Date string            `json:"date"`
	Sent map[string]uint64 `json:"sent"`
}

// Load returns the counts recorded for the UTC day of now. A missing or unreadable file, or one
// from another day, counts nothing.
func (c *Counters) Load(now time.Time) map[netip.Addr]uint64 {
	counts := make(map[netip.Addr]uint64)
	raw, err := os.ReadFile(c.path)
	if err != nil {
		return counts
	}
	var record countersRecord
	if json.Unmarshal(raw, &record) != nil || record.Date != utcDate(now) {
		return counts
	}
	for ip, count := range record.Sent {
		if address, err := netip.ParseAddr(ip); err == nil {
			counts[address] = count
		}
	}
	return counts
}

// Save records counts for the UTC day of now, replacing the file atomically.
func (c *Counters) Save(now time.Time, counts map[netip.Addr]uint64) error {
	record := countersRecord{Date: utcDate(now), Sent: make(map[string]uint64, len(counts))}
	for ip, count := range counts {
		record.Sent[ip.String()] = count
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return fmt.Errorf("edge: encode counters: %w", err)
	}
	temp := c.path + ".tmp"
	if err := os.WriteFile(temp, raw, 0o600); err != nil {
		return fmt.Errorf("edge: write counters: %w", err)
	}
	if err := os.Rename(temp, c.path); err != nil {
		return fmt.Errorf("edge: replace counters: %w", err)
	}
	return nil
}

// sentToday returns today's count of every IP across the agent's pools.
func (a *Agent) sentToday(now time.Time) map[netip.Addr]uint64 {
	counts := make(map[netip.Addr]uint64)
	for _, pool := range a.Pools() {
		for ip, count := range pool.SentToday(now) {
			counts[ip] = count
		}
	}
	return counts
}

// saveCounters writes the counts every interval until done is closed.
func (a *Agent) saveCounters(done <-chan struct{}, interval time.Duration) {
	if a.counters == nil {
		return
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-done:
			return
		case <-ticker.C:
			a.saveCounts()
		}
	}
}

// saveCounts writes the counts now.
func (a *Agent) saveCounts() {
	if a.counters == nil {
		return
	}
	now := a.now()
	if err := a.counters.Save(now, a.sentToday(now)); err != nil {
		a.logger.Warn("edge counters save failed", "err", err)
	}
}
