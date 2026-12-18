// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/telemetry"
)

// An agent reports every minute: its IPs (bind and public address), each IP's FCrDNS result and
// sends today, its capacity, version, and configuration generation (docs/design/delivery.md,
// "Edge agents"). The control plane records reports in the IP inventory, and an IP becomes active
// only while its PTR resolves back to it. A check the resolver could not answer is reported as
// indeterminate, which leaves the IP as it is.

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
	// indeterminate is set when the latest lookup failed: ptr, ok, and checkedAt are then the last
	// definitive result, or empty when there is none, and the IP is checked again at the next report.
	indeterminate bool
}

// fcrdnsCache keeps each IP's last check. It is safe for concurrent use.
type fcrdnsCache struct {
	mu      sync.Mutex
	results map[netip.Addr]fcrdnsResult
}

// check returns the IP's FCrDNS result, checking again when the last check is older than
// fcrdnsInterval or could not be completed: the first PTR name, and whether that name resolves
// back to the IP.
//
// A resolver failure is not a failed check: an IP whose check fails is paused, and a resolver
// timeout says nothing about its PTR. The result keeps the last definitive answer and is marked
// indeterminate, so the control plane leaves the IP as it is. The failure is logged when it starts
// and when it ends, not at every report.
func (c *fcrdnsCache) check(ctx context.Context, logger *slog.Logger, resolver Resolver, ip netip.Addr, now time.Time) fcrdnsResult {
	c.mu.Lock()
	cached, ok := c.results[ip]
	c.mu.Unlock()
	if ok && !cached.indeterminate && now.Sub(cached.checkedAt) < fcrdnsInterval {
		return cached
	}
	ptr, fcrdnsOK, err := lookupFCrDNS(ctx, resolver, ip)
	result := fcrdnsResult{ptr: ptr, ok: fcrdnsOK, checkedAt: now}
	switch {
	case err != nil:
		result = fcrdnsResult{ptr: cached.ptr, ok: cached.ok, checkedAt: cached.checkedAt, indeterminate: true}
		if !cached.indeterminate {
			logger.WarnContext(ctx, "edge FCrDNS lookup failed; reporting it as indeterminate and retrying at the next report",
				"ip", ip.String(), "err", err)
		}
	case cached.indeterminate:
		logger.InfoContext(ctx, "edge FCrDNS lookup recovered", "ip", ip.String(), "fcrdns_ok", fcrdnsOK)
	}
	c.mu.Lock()
	c.results[ip] = result
	c.mu.Unlock()
	return result
}

// lookupFCrDNS returns the IP's first PTR name and whether it resolves back to the IP. A missing
// PTR or forward record is a definitive answer, not an error; the error is set only when the
// resolver could not answer.
func lookupFCrDNS(ctx context.Context, resolver Resolver, ip netip.Addr) (string, bool, error) {
	names, err := resolver.LookupAddr(ctx, ip.String())
	if len(names) == 0 {
		if err != nil && !isNotFound(err) {
			return "", false, fmt.Errorf("PTR lookup: %w", err)
		}
		return "", false, nil
	}
	ptr := strings.TrimSuffix(names[0], ".")
	addresses, err := resolver.LookupNetIP(ctx, "ip", ptr)
	if slices.Contains(addresses, ip) {
		return ptr, true, nil
	}
	if err != nil && !isNotFound(err) {
		return ptr, false, fmt.Errorf("forward lookup of %s: %w", ptr, err)
	}
	return ptr, false, nil
}

// isNotFound reports whether a lookup failed because the name or record does not exist (NXDOMAIN
// or no data), which answers the check, rather than because the resolver could not answer.
func isNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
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
	result := a.fcrdns.check(ctx, telemetry.LoggerWithTrace(a.logger, ctx), a.resolver, public, now)
	reported.PtrHostname, reported.FcrdnsOk, reported.FcrdnsIndeterminate = result.ptr, result.ok, result.indeterminate
	if !result.checkedAt.IsZero() {
		reported.FcrdnsCheckedAtUnixMs = result.checkedAt.UnixMilli()
	}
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
