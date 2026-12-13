// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package httpguard

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

var (
	publicIPv6UnicastPrefix = netip.MustParsePrefix("2000::/3")

	// defaultNonPublicDestinationPrefixes covers special-use ranges that are
	// not reliably excluded by netip's private/loopback/link-local predicates.
	defaultNonPublicDestinationPrefixes = []netip.Prefix{
		netip.MustParsePrefix("0.0.0.0/8"),
		netip.MustParsePrefix("10.0.0.0/8"),
		netip.MustParsePrefix("100.64.0.0/10"),
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("169.254.0.0/16"),
		netip.MustParsePrefix("172.16.0.0/12"),
		netip.MustParsePrefix("192.0.0.0/24"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("192.88.99.0/24"),
		netip.MustParsePrefix("192.168.0.0/16"),
		netip.MustParsePrefix("198.18.0.0/15"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
		netip.MustParsePrefix("224.0.0.0/4"),
		netip.MustParsePrefix("240.0.0.0/4"),
		netip.MustParsePrefix("64:ff9b::/96"),
		netip.MustParsePrefix("64:ff9b:1::/48"),
		netip.MustParsePrefix("100::/64"),
		netip.MustParsePrefix("2001::/23"),
		netip.MustParsePrefix("2001:2::/48"),
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("2002::/16"),
		netip.MustParsePrefix("3fff::/20"),
		netip.MustParsePrefix("fc00::/7"),
		netip.MustParsePrefix("fe80::/10"),
		netip.MustParsePrefix("fec0::/10"),
		netip.MustParsePrefix("ff00::/8"),
	}
)

// ValidateStatusCallbackURL accepts only absolute HTTPS URLs for fire-and-forget
// status callbacks.
func ValidateStatusCallbackURL(value string) (string, error) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "", fmt.Errorf("status callback URL is empty")
	}
	parsed, err := url.ParseRequestURI(trimmed)
	if err != nil {
		return "", fmt.Errorf("status callback URL is invalid: %w", err)
	}
	if parsed.Scheme != "https" || parsed.Host == "" {
		return "", fmt.Errorf("status callback URL must be absolute https")
	}
	return parsed.String(), nil
}

// NewStatusCallbackClient returns an HTTP client suitable for untrusted callback
// destinations. It does not follow redirects and blocks non-public resolved IPs.
func NewStatusCallbackClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	dialer := SafeDialer{
		Context: "status callback",
		Dialer: net.Dialer{
			Timeout:   timeout,
			KeepAlive: 30 * time.Second,
		},
		Resolver: net.DefaultResolver,
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			DialContext:           dialer.DialContext,
			ForceAttemptHTTP2:     true,
			MaxIdleConns:          16,
			IdleConnTimeout:       30 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
		},
	}
}

// SafeDialer dials only public destinations: every resolved address is checked
// against blocked CIDRs and, unless AllowPrivate, against non-public ranges.
// The zero value dials with the default resolver and dialer.
type SafeDialer struct {
	Context      string
	Resolver     *net.Resolver
	Blocked      []netip.Prefix
	AllowPrivate bool
	Dialer       net.Dialer
}

// DialContext resolves the host and dials the first address that passes
// public-destination validation. Blocked or non-public addresses are skipped;
// when none remain it returns the blocking error instead of connecting.
func (d SafeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("%s destination address %q is invalid: %w", d.context(), address, err)
	}
	addrs, err := d.resolve(ctx, host)
	if err != nil {
		return nil, err
	}
	var lastBlocked error
	for _, addr := range addrs {
		addr = addr.Unmap()
		if err := ValidatePublicDestinationAddr(addr, d.Blocked, d.AllowPrivate, d.context()); err != nil {
			lastBlocked = err
			continue
		}
		return d.Dialer.DialContext(ctx, network, net.JoinHostPort(addr.String(), port))
	}
	if lastBlocked != nil {
		return nil, lastBlocked
	}
	return nil, fmt.Errorf("%s destination %q resolved no usable addresses", d.context(), host)
}

func (d SafeDialer) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return []netip.Addr{addr}, nil
	}
	resolver := d.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	ips, err := resolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve %s destination %q: %w", d.context(), host, err)
	}
	out := make([]netip.Addr, 0, len(ips))
	for _, ip := range ips {
		addr, ok := netip.AddrFromSlice(ip.IP)
		if ok {
			out = append(out, addr)
		}
	}
	return out, nil
}

func (d SafeDialer) context() string {
	if strings.TrimSpace(d.Context) == "" {
		return "http"
	}
	return strings.TrimSpace(d.Context)
}

// ValidatePublicDestinationAddr rejects invalid, blocked, or non-public
// addresses unless allowPrivate permits private ranges. It never dials; it
// only decides whether a resolved address is safe to use.
func ValidatePublicDestinationAddr(addr netip.Addr, blocked []netip.Prefix, allowPrivate bool, contextLabel string) error {
	if strings.TrimSpace(contextLabel) == "" {
		contextLabel = "http"
	}
	if !addr.IsValid() {
		return fmt.Errorf("%s destination resolved invalid address", contextLabel)
	}
	addr = addr.Unmap()
	for _, prefix := range blocked {
		if prefix.Contains(addr) {
			return fmt.Errorf("%s destination address %s is blocked by CIDR policy", contextLabel, addr)
		}
	}
	if !allowPrivate && !isPublicAddr(addr) {
		return fmt.Errorf("%s destination address %s is not public", contextLabel, addr)
	}
	return nil
}

// isPublicAddr reports whether an unmapped address is public: global unicast, inside the public
// IPv6 unicast range, outside every default non-public prefix, and none of private, loopback,
// link-local, multicast, or unspecified.
func isPublicAddr(addr netip.Addr) bool {
	if !addr.IsGlobalUnicast() {
		return false
	}
	if addr.Is6() && !publicIPv6UnicastPrefix.Contains(addr) {
		return false
	}
	for _, prefix := range defaultNonPublicDestinationPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	return !addr.IsPrivate() && !addr.IsLoopback() && !addr.IsLinkLocalUnicast() &&
		!addr.IsLinkLocalMulticast() && !addr.IsMulticast() && !addr.IsUnspecified()
}

// ParseBlockedPrefixes parses CIDR strings into prefixes, silently skipping
// invalid entries so one bad value cannot disable the whole block list.
func ParseBlockedPrefixes(values []string) []netip.Prefix {
	out := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(value))
		if err == nil {
			out = append(out, prefix)
		}
	}
	return out
}
