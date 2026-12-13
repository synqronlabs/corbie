// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
)

// An agent reports every minute: its IPs (bind and public address), each IP's FCrDNS result and
// sends today, its capacity, version, and configuration generation (core/docs/design/delivery.md,
// "Edge agents"). The control plane records reports in the IP inventory, and an IP becomes active
// only while its PTR resolves back to it.

// fcrdnsInterval is how often each IP's FCrDNS is checked again.
const fcrdnsInterval = time.Hour

// Resolver resolves PTR and address records. *net.Resolver implements it.
type Resolver interface {
	LookupAddr(ctx context.Context, address string) ([]string, error)
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// fcrdnsResult is one IP's last FCrDNS check.
type fcrdnsResult struct {
	ptr       string
	ok        bool
	checkedAt time.Time
}

// fcrdnsCache keeps each IP's last check. It is safe for concurrent use.
type fcrdnsCache struct {
	mu      sync.Mutex
	results map[netip.Addr]fcrdnsResult
}

// check returns the IP's FCrDNS result, checking again when the last check is older than
// fcrdnsInterval: the first PTR name, and whether that name resolves back to the IP.
func (c *fcrdnsCache) check(ctx context.Context, resolver Resolver, ip netip.Addr, now time.Time) fcrdnsResult {
	c.mu.Lock()
	cached, ok := c.results[ip]
	c.mu.Unlock()
	if ok && now.Sub(cached.checkedAt) < fcrdnsInterval {
		return cached
	}
	result := fcrdnsResult{checkedAt: now}
	if names, err := resolver.LookupAddr(ctx, ip.String()); err == nil && len(names) > 0 {
		result.ptr = strings.TrimSuffix(names[0], ".")
		if addresses, err := resolver.LookupNetIP(ctx, "ip", result.ptr); err == nil {
			result.ok = slices.Contains(addresses, ip)
		}
	}
	c.mu.Lock()
	c.results[ip] = result
	c.mu.Unlock()
	return result
}

// Report returns the agent's report at now.
func (a *Agent) Report(ctx context.Context, now time.Time) *events.EdgeAgentReport {
	report := &events.EdgeAgentReport{
		AgentId:          a.cfg.AgentID.String(),
		ReportedAtUnixMs: now.UnixMilli(),
		Version:          a.cfg.Version,
		ConfigGeneration: a.generation.Load(),
		Capacity: &events.AgentCapacity{
			MaxConcurrentDeliveries: uint32(a.cfg.MaxConcurrent),                        // #nosec G115 -- a configured bound
			ActiveDeliveries:        uint32(max(a.cfg.MaxConcurrent-a.slots.idle(), 0)), // #nosec G115 -- bounded by it
		},
	}
	inPools := make(map[netip.Addr]bool)
	for _, pool := range a.Pools() {
		for _, ip := range pool.IPs(now) {
			reported := &events.ReportedIP{
				PublicIp: ip.Public.String(), BindIp: ip.Bind.String(), SentToday: ip.SentToday, SentTodayDate: ip.Date,
			}
			if !ip.LastSent.IsZero() {
				reported.LastSentAtUnixMs = ip.LastSent.UnixMilli()
			}
			a.checkFCrDNS(ctx, reported, ip.Public, now)
			report.Ips = append(report.Ips, reported)
			inPools[ip.Public] = true
		}
	}
	// The control plane assigns an address to the agent that reports it, so an address the agent
	// declares is reported before any pool holds it.
	for public, bind := range a.cfg.Binds {
		if inPools[public] {
			continue
		}
		reported := &events.ReportedIP{PublicIp: public.String(), BindIp: bind.String()}
		a.checkFCrDNS(ctx, reported, public, now)
		report.Ips = append(report.Ips, reported)
	}
	slices.SortFunc(report.GetIps(), func(x, y *events.ReportedIP) int { return strings.Compare(x.GetPublicIp(), y.GetPublicIp()) })
	return report
}

// checkFCrDNS fills in the address's FCrDNS result.
func (a *Agent) checkFCrDNS(ctx context.Context, reported *events.ReportedIP, public netip.Addr, now time.Time) {
	if a.resolver == nil {
		return
	}
	result := a.fcrdns.check(ctx, a.resolver, public, now)
	reported.PtrHostname, reported.FcrdnsOk, reported.FcrdnsCheckedAtUnixMs = result.ptr, result.ok, result.checkedAt.UnixMilli()
}

// report publishes the agent's report every interval until done is closed.
func (a *Agent) report(ctx context.Context, done <-chan struct{}, publisher messaging.Publisher, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		now := a.now().UTC()
		report := a.Report(ctx, now)
		if err := publisher.Publish(ctx, messaging.EdgeReportSubject(a.cfg.AgentID), report); err != nil {
			a.logger.WarnContext(ctx, "edge report publish failed", "err", err)
		}
		select {
		case <-done:
			return
		case <-ticker.C:
		}
	}
}

// netResolver is the system resolver.
var netResolver Resolver = net.DefaultResolver
