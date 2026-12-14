// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

var testDashboardKey = []byte(strings.Repeat("d", 32))

// resolved runs a request from remote with the given X-Forwarded-For through c and returns the
// address the limits would key on.
func resolved(t *testing.T, c ClientAddresses, remote string, headers map[string]string) string {
	t.Helper()
	var got string
	handler := c.Handler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = clientAddress(r) }))
	request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
	request.RemoteAddr = remote
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	handler.ServeHTTP(httptest.NewRecorder(), request)
	return got
}

func sign(key []byte, address string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(address))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// The dashboard's test pins the same value (apps/dashboard/src/lib/server/client-address.test.ts).
func TestClientAddressSignatureMatchesTheDashboards(t *testing.T) {
	assert.Equal(t, "Y4mUCDO1al_99bXFQMyU7676bn8eFpiKBv1C-3zTk6U", sign(testDashboardKey, "203.0.113.7"))
}

func TestClientAddressIgnoresForwardedForFromAnUntrustedPeer(t *testing.T) {
	headers := map[string]string{"X-Forwarded-For": "203.0.113.7"}
	assert.Equal(t, "198.51.100.9", resolved(t, ClientAddresses{}, "198.51.100.9:1234", headers),
		"with no trusted proxies a client cannot choose its own address")
	trusted := ClientAddresses{Proxies: []netip.Prefix{netip.MustParsePrefix("10.244.0.0/16")}}
	assert.Equal(t, "198.51.100.9", resolved(t, trusted, "198.51.100.9:1234", headers))
}

func TestClientAddressTakesTheRightmostHopNoTrustedProxyOwns(t *testing.T) {
	c := ClientAddresses{Proxies: []netip.Prefix{netip.MustParsePrefix("10.244.0.0/16")}}
	// The client wrote 192.0.2.1 itself; the ingress appended the address it saw.
	headers := map[string]string{"X-Forwarded-For": "192.0.2.1, 203.0.113.7, 10.244.3.4"}
	assert.Equal(t, "203.0.113.7", resolved(t, c, "10.244.0.5:1234", headers))
	assert.Equal(t, "10.244.0.5", resolved(t, c, "10.244.0.5:1234", nil), "a trusted peer without a header is itself")
	assert.Equal(t, "10.244.3.4", resolved(t, c, "10.244.0.5:1234", map[string]string{"X-Forwarded-For": "garbage, 10.244.3.4"}),
		"an unparseable hop stops the walk at the last trusted one")
}

func TestClientAddressBelievesOnlyTheDashboardsSignature(t *testing.T) {
	c := ClientAddresses{DashboardKey: testDashboardKey}
	signed := map[string]string{ClientAddressHeader: "203.0.113.7", ClientAddressSignatureHeader: sign(testDashboardKey, "203.0.113.7")}
	assert.Equal(t, "203.0.113.7", resolved(t, c, "198.51.100.9:1234", signed))

	forged := map[string]string{ClientAddressHeader: "203.0.113.8", ClientAddressSignatureHeader: sign(testDashboardKey, "203.0.113.7")}
	other := map[string]string{ClientAddressHeader: "2001:db8::1", ClientAddressSignatureHeader: sign(testDashboardKey, "2001:db8::1")}
	assert.Equal(t, "2001:db8::1", resolved(t, c, "198.51.100.9:1234", other))
	assert.Equal(t, "198.51.100.9", resolved(t, c, "198.51.100.9:1234", forged))
	otherKey := map[string]string{ClientAddressHeader: "203.0.113.7", ClientAddressSignatureHeader: sign([]byte(strings.Repeat("x", 32)), "203.0.113.7")}
	assert.Equal(t, "198.51.100.9", resolved(t, c, "198.51.100.9:1234", otherKey))
	assert.Equal(t, "198.51.100.9", resolved(t, ClientAddresses{}, "198.51.100.9:1234", signed),
		"without a dashboard key the headers are ignored")
}
