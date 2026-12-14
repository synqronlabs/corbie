// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// The headers the dashboard's server sets when it calls the control plane for a browser: the
// browser's address, and an HMAC-SHA256 of it under the dashboard key, base64url without padding.
const (
	ClientAddressHeader          = "Corbie-Client-Address"
	ClientAddressSignatureHeader = "Corbie-Client-Address-Signature"
)

// ClientAddresses finds the address a request came from, which keys the per-address rate limits.
// The zero value uses the connection's remote address only.
type ClientAddresses struct {
	// Proxies are the trusted proxies: X-Forwarded-For is read only from them.
	Proxies []netip.Prefix
	// DashboardKey verifies the dashboard's address headers. Empty ignores them.
	DashboardKey []byte
}

type clientAddressKey struct{}

// Handler resolves each request's address once and keeps it in the request's context.
func (c ClientAddresses) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), clientAddressKey{}, c.resolve(r))
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// resolve is the dashboard's signed address when it verifies; otherwise the rightmost forwarded
// address no trusted proxy owns, when the connection comes from a trusted proxy; otherwise the
// connection's remote address. A client can set X-Forwarded-For to anything, so only the hops
// that trusted proxies appended are believed.
func (c ClientAddresses) resolve(r *http.Request) string {
	if address, ok := c.dashboardAddress(r); ok {
		return address
	}
	peer, ok := parseAddr(remoteHost(r.RemoteAddr))
	if !ok {
		return remoteHost(r.RemoteAddr)
	}
	if !c.trusted(peer) {
		return peer.String()
	}
	hops := forwardedHops(r.Header.Values("X-Forwarded-For"))
	client := peer
	for i := len(hops) - 1; i >= 0; i-- {
		hop, ok := parseAddr(hops[i])
		if !ok {
			break
		}
		client = hop
		if !c.trusted(hop) {
			break
		}
	}
	return client.String()
}

// dashboardAddress is the address the dashboard signed, when its signature verifies.
func (c ClientAddresses) dashboardAddress(r *http.Request) (string, bool) {
	if len(c.DashboardKey) == 0 {
		return "", false
	}
	raw := strings.TrimSpace(r.Header.Get(ClientAddressHeader))
	signature, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(r.Header.Get(ClientAddressSignatureHeader)))
	if raw == "" || err != nil {
		return "", false
	}
	mac := hmac.New(sha256.New, c.DashboardKey)
	mac.Write([]byte(raw))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return "", false
	}
	address, ok := parseAddr(raw)
	if !ok {
		return "", false
	}
	return address.String(), true
}

func (c ClientAddresses) trusted(addr netip.Addr) bool {
	for _, prefix := range c.Proxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

// forwardedHops are the X-Forwarded-For entries in order, across repeated headers.
func forwardedHops(values []string) []string {
	var hops []string
	for _, value := range values {
		for hop := range strings.SplitSeq(value, ",") {
			hops = append(hops, strings.TrimSpace(hop))
		}
	}
	return hops
}

func parseAddr(raw string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.Unmap(), true
}

func remoteHost(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		return strings.TrimSpace(remote)
	}
	return host
}

// clientAddress is the address ClientAddresses.Handler resolved for the request, or the
// connection's remote address when the request did not pass through it.
func clientAddress(r *http.Request) string {
	if r == nil {
		return "unknown"
	}
	if address, ok := r.Context().Value(clientAddressKey{}).(string); ok && address != "" {
		return address
	}
	return remoteHost(r.RemoteAddr)
}
