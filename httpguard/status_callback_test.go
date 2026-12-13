// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package httpguard

import (
	"net/http"
	"net/netip"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateStatusCallbackURLRequiresAbsoluteHTTPS(t *testing.T) {
	normalized, err := ValidateStatusCallbackURL(" https://status.example.test/hook?event=1 ")
	require.NoError(t, err)
	assert.Equal(t, "https://status.example.test/hook?event=1", normalized)

	_, err = ValidateStatusCallbackURL("http://status.example.test/hook")
	require.Error(t, err)
	require.ErrorContains(t, err, "absolute https")

	_, err = ValidateStatusCallbackURL("/relative")
	require.Error(t, err)
}

func TestValidatePublicDestinationAddrBlocksNonPublicAddresses(t *testing.T) {
	blocked := []netip.Addr{
		netip.MustParseAddr("0.1.2.3"),
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("10.0.0.4"),
		netip.MustParseAddr("100.64.0.1"),
		netip.MustParseAddr("169.254.169.254"),
		netip.MustParseAddr("192.0.0.1"),
		netip.MustParseAddr("192.0.2.1"),
		netip.MustParseAddr("192.88.99.1"),
		netip.MustParseAddr("198.18.0.1"),
		netip.MustParseAddr("198.51.100.1"),
		netip.MustParseAddr("203.0.113.1"),
		netip.MustParseAddr("240.0.0.1"),
		netip.MustParseAddr("::1"),
		netip.MustParseAddr("64:ff9b:1::1"),
		netip.MustParseAddr("100::1"),
		netip.MustParseAddr("2001:2::1"),
		netip.MustParseAddr("2001:db8::1"),
		netip.MustParseAddr("2002::1"),
		netip.MustParseAddr("3fff::1"),
		netip.MustParseAddr("fc00::1"),
		netip.MustParseAddr("fec0::1"),
		netip.MustParseAddr("ff02::1"),
		netip.MustParseAddr("0.0.0.0"),
	}
	for _, addr := range blocked {
		err := ValidatePublicDestinationAddr(addr, nil, false, "status callback")
		require.Error(t, err, "addr %s", addr)
		require.ErrorContains(t, err, "not public")
	}

	err := ValidatePublicDestinationAddr(netip.MustParseAddr("93.184.216.34"), nil, false, "status callback")
	require.NoError(t, err)

	err = ValidatePublicDestinationAddr(netip.MustParseAddr("2606:2800:220:1:248:1893:25c8:1946"), nil, false, "status callback")
	require.NoError(t, err)
}

func TestValidatePublicDestinationAddrHonorsBlockedCIDRs(t *testing.T) {
	err := ValidatePublicDestinationAddr(
		netip.MustParseAddr("203.0.113.7"),
		[]netip.Prefix{netip.MustParsePrefix("203.0.113.0/24")},
		true,
		"status callback",
	)
	require.Error(t, err)
	assert.ErrorContains(t, err, "blocked by CIDR policy")
}

func TestStatusCallbackClientDoesNotFollowRedirects(t *testing.T) {
	client := NewStatusCallbackClient(100 * time.Millisecond)
	require.NotNil(t, client.CheckRedirect)

	err := client.CheckRedirect(&http.Request{}, []*http.Request{{}})

	assert.ErrorIs(t, err, http.ErrUseLastResponse)
}
