// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"context"
	"net"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ravenclient "github.com/synqronlabs/raven/client"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
)

type transportTestResolver struct {
	mxs       []*net.MX
	addresses []netip.Addr
}

func (r transportTestResolver) LookupMX(context.Context, string) ([]*net.MX, error) {
	return r.mxs, nil
}

func (r transportTestResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return r.addresses, nil
}

func TestResolveMXAddressesAllowsPublicAddresses(t *testing.T) {
	transport := NewRavenTransport(config.Delivery{}, nil)
	transport.resolver = transportTestResolver{addresses: []netip.Addr{
		netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("2606:4700:4700::1111"),
	}}

	addresses, err := transport.resolveMXAddresses(t.Context(), "mx.example.test", "", false)

	require.NoError(t, err)
	assert.Equal(t, []netip.Addr{
		netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("2606:4700:4700::1111"),
	}, addresses)
}

func TestResolveMXAddressesRejectsPrivateOnlyResolution(t *testing.T) {
	transport := NewRavenTransport(config.Delivery{}, nil)
	transport.resolver = transportTestResolver{addresses: []netip.Addr{
		netip.MustParseAddr("127.0.0.1"),
		netip.MustParseAddr("0.0.0.0"),
		netip.MustParseAddr("169.254.10.20"),
		netip.MustParseAddr("10.20.30.40"),
		netip.MustParseAddr("224.0.0.1"),
		netip.MustParseAddr("192.0.2.10"),
		netip.MustParseAddr("::"),
		netip.MustParseAddr("fe80::1"),
		netip.MustParseAddr("fc00::1"),
		netip.MustParseAddr("ff02::1"),
		netip.MustParseAddr("::ffff:127.0.0.1"),
	}}

	addresses, err := transport.resolveMXAddresses(t.Context(), "mx.example.test", "", false)

	require.Error(t, err)
	assert.Empty(t, addresses)
	assert.Contains(t, err.Error(), "resolved no public addresses")
}

func TestResolveMXAddressesUsesOnlyPublicAddressesFromMixedResolution(t *testing.T) {
	transport := NewRavenTransport(config.Delivery{}, nil)
	transport.resolver = transportTestResolver{addresses: []netip.Addr{
		netip.MustParseAddr("10.20.30.40"),
		netip.MustParseAddr("::ffff:8.8.4.4"),
		netip.MustParseAddr("fe80::1"),
		netip.MustParseAddr("2606:4700:4700::1111"),
	}}

	addresses, err := transport.resolveMXAddresses(t.Context(), "mx.example.test", "", false)

	require.NoError(t, err)
	assert.Equal(t, []netip.Addr{
		netip.MustParseAddr("8.8.4.4"),
		netip.MustParseAddr("2606:4700:4700::1111"),
	}, addresses)
}

// A sender identity is bound to one address family, so a resolved address in the
// other family cannot be dialed at all: net.Dialer rejects the mismatched pair
// before it sends a packet. Keeping such an address would surface an
// address-family mismatch as a network connect failure.
func TestResolveMXAddressesDropsAddressesTheSenderFamilyCannotDial(t *testing.T) {
	transport := NewRavenTransport(config.Delivery{}, nil)
	transport.resolver = transportTestResolver{addresses: []netip.Addr{
		netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("2606:4700:4700::1111"),
		netip.MustParseAddr("2606:4700:4700::1001"),
	}}

	addresses, err := transport.resolveMXAddresses(t.Context(), "mx.example.test", "10.40.0.241", false)

	require.NoError(t, err)
	assert.Equal(t, []netip.Addr{netip.MustParseAddr("8.8.8.8")}, addresses)
}

func TestResolveMXAddressesRejectsAHostWithNoSenderCompatibleAddress(t *testing.T) {
	transport := NewRavenTransport(config.Delivery{}, nil)
	transport.resolver = transportTestResolver{addresses: []netip.Addr{
		netip.MustParseAddr("2606:4700:4700::1111"),
	}}

	addresses, err := transport.resolveMXAddresses(t.Context(), "mx.example.test", "10.40.0.241", false)

	require.Error(t, err)
	require.ErrorIs(t, err, errMXNoCompatibleAddresses)
	require.NotErrorIs(t, err, errMXNoPublicAddresses)
	assert.Empty(t, addresses)
}

func TestResolveMXAddressesKeepsIPv6ForAnIPv6Sender(t *testing.T) {
	transport := NewRavenTransport(config.Delivery{}, nil)
	transport.resolver = transportTestResolver{addresses: []netip.Addr{
		netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("2606:4700:4700::1111"),
	}}

	addresses, err := transport.resolveMXAddresses(t.Context(), "mx.example.test", "2001:db8::1", false)

	require.NoError(t, err)
	assert.Equal(t, []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111")}, addresses)
}

type erroringTransportResolver struct{ err error }

func (r erroringTransportResolver) LookupMX(context.Context, string) ([]*net.MX, error) {
	return nil, r.err
}

func (r erroringTransportResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, nil
}

func TestDeliverDirectClassifiesResolutionFailures(t *testing.T) {
	task := func(recipient string) *events.SmtpEgressTask {
		return &events.SmtpEgressTask{
			Payload: &events.Payload{Envelope: &events.Envelope{
				RcptTo: []*events.Recipient{{Address: recipient}},
			}},
			DeliveryTarget: &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_DirectMx{DirectMx: &events.DirectMxDelivery{}}},
		}
	}

	tests := []struct {
		name         string
		resolver     MXResolver
		task         *events.SmtpEgressTask
		source       DeliverySource
		want         DeliveryReason
		wantAttempts int
	}{
		{
			name:     "empty recipient domain",
			resolver: transportTestResolver{},
			task:     task("no-domain"),
			want:     ReasonRecipientDomainEmpty,
		},
		{
			name:     "no mx records",
			resolver: transportTestResolver{},
			task:     task("user@example.test"),
			want:     ReasonNoMXRecords,
		},
		{
			name:     "dns failure",
			resolver: erroringTransportResolver{err: &net.DNSError{Err: "no such host"}},
			task:     task("user@example.test"),
			want:     ReasonDNSFailure,
		},
		{
			name:     "dns temporary",
			resolver: erroringTransportResolver{err: &net.DNSError{IsTemporary: true}},
			task:     task("user@example.test"),
			want:     ReasonDNSTemporary,
		},
		{
			name: "mx resolves no public address",
			resolver: transportTestResolver{
				mxs:       []*net.MX{{Host: "mx.example.test."}},
				addresses: []netip.Addr{netip.MustParseAddr("10.0.0.1")},
			},
			task:         task("user@example.test"),
			want:         ReasonMXNoPublicAddress,
			wantAttempts: 1,
		},
		{
			name: "mx resolves only an address the sender family cannot dial",
			resolver: transportTestResolver{
				mxs:       []*net.MX{{Host: "mx.example.test."}},
				addresses: []netip.Addr{netip.MustParseAddr("2606:4700:4700::1111")},
			},
			task:         task("user@example.test"),
			source:       DeliverySource{PublicAddress: "63.183.7.85", BindAddress: "10.40.0.241"},
			want:         ReasonMXAddressFamilyUnsupported,
			wantAttempts: 1,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			transport := NewRavenTransport(config.Delivery{}, nil)
			transport.resolver = test.resolver
			result := transport.Deliver(t.Context(), test.task, Message{}, test.source)
			assert.Equal(t, test.want, result.Reason)
			require.Len(t, result.Attempts, test.wantAttempts)
		})
	}
}

func TestDeliveryResultReachedRemote(t *testing.T) {
	// The refund rule keys on whether a remote server answered. A connection, DNS,
	// or TLS failure produces no reply, while any reply means the pool's address
	// was exposed to the destination and the warmup capacity was fairly spent.
	assert.False(t, DeliveryResult{Status: DeliveryStatusDeferred, Reason: ReasonConnectFailure}.ReachedRemote())
	assert.False(t, DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonDNSFailure}.ReachedRemote())
	assert.False(t, DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonUnreadableMessage}.ReachedRemote())
	assert.True(t, DeliveryResult{Status: DeliveryStatusDeferred, SMTPCode: 421}.ReachedRemote())
	assert.True(t, DeliveryResult{Status: DeliveryStatusFailed, SMTPCode: 550}.ReachedRemote())
	assert.True(t, DeliveryResult{Status: DeliveryStatusDelivered, SMTPCode: 250}.ReachedRemote())

	// A direct-MX task walks the MX list, so the collapsed result can carry no
	// reply while an earlier host did answer. The token was spent against that
	// host, so the attempt history has to be consulted too.
	assert.True(t, DeliveryResult{
		Status:   DeliveryStatusDeferred,
		Reason:   ReasonConnectFailure,
		Attempts: []DeliveryAttempt{{Host: "mx1.example.test", SMTPCode: 421}, {Host: "mx2.example.test"}},
	}.ReachedRemote())
	assert.False(t, DeliveryResult{
		Status:   DeliveryStatusDeferred,
		Reason:   ReasonConnectFailure,
		Attempts: []DeliveryAttempt{{Host: "mx1.example.test"}, {Host: "mx2.example.test"}},
	}.ReachedRemote())
}

func TestDirectMXPoolPinsDialTargetsAndPreservesTLSServerName(t *testing.T) {
	transport := NewRavenTransport(config.Delivery{}, nil)
	var dialTargets []string
	transport.newDialer = func(host string, port int) *ravenclient.Dialer {
		dialTargets = append(dialTargets, net.JoinHostPort(host, "25"))
		return ravenclient.NewDialer(host, port)
	}
	addresses := []netip.Addr{
		netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("2606:4700:4700::1111"),
	}

	pool := transport.getPool(dialTarget{key: directMXPoolKey("", "mx.example.test", 25, addresses), host: "mx.example.test", port: 25, addresses: addresses})

	assert.Equal(t, []string{"8.8.8.8:25", "[2606:4700:4700::1111]:25"}, dialTargets)
	dialer, ok := pool.dialer.(ravenSMTPDialer)
	require.True(t, ok)
	require.Len(t, dialer.dialers, 2)
	for _, candidate := range dialer.dialers {
		assert.Equal(t, "mx.example.test", candidate.TLSConfig.ServerName)
		assert.NotEqual(t, "mx.example.test", candidate.Host)
	}
}

func TestDirectMXPoolChangesWhenResolvedAddressSetChanges(t *testing.T) {
	transport := NewRavenTransport(config.Delivery{}, nil)
	firstAddresses := []netip.Addr{
		netip.MustParseAddr("8.8.8.8"),
		netip.MustParseAddr("2606:4700:4700::1111"),
	}
	reorderedAddresses := []netip.Addr{firstAddresses[1], firstAddresses[0]}
	changedAddresses := []netip.Addr{
		netip.MustParseAddr("8.8.4.4"),
		netip.MustParseAddr("2606:4700:4700::1111"),
	}

	firstKey := directMXPoolKey("203.0.114.10", "mx.example.test", 25, firstAddresses)
	reorderedKey := directMXPoolKey("203.0.114.10", "mx.example.test", 25, reorderedAddresses)
	changedKey := directMXPoolKey("203.0.114.10", "mx.example.test", 25, changedAddresses)
	firstPool := transport.getPool(dialTarget{key: firstKey, host: "mx.example.test", port: 25, addresses: firstAddresses})
	reorderedPool := transport.getPool(dialTarget{key: reorderedKey, host: "mx.example.test", port: 25, addresses: reorderedAddresses})
	changedPool := transport.getPool(dialTarget{key: changedKey, host: "mx.example.test", port: 25, addresses: changedAddresses})

	assert.Equal(t, firstKey, reorderedKey)
	assert.Same(t, firstPool, reorderedPool)
	assert.NotEqual(t, firstKey, changedKey)
	assert.NotSame(t, firstPool, changedPool)
	assert.Len(t, transport.pools, 2)

	dialer, ok := changedPool.dialer.(ravenSMTPDialer)
	require.True(t, ok)
	require.Len(t, dialer.dialers, 2)
	assert.Equal(t, "8.8.4.4", dialer.dialers[0].Host)
	assert.Equal(t, "2606:4700:4700::1111", dialer.dialers[1].Host)
}

func TestResolveMXAddressesAllowsPrivateDestinationsForTheLocalSimulation(t *testing.T) {
	transport := NewRavenTransport(config.Delivery{AllowPrivateDestinations: true}, nil)
	transport.resolver = transportTestResolver{addresses: []netip.Addr{
		netip.MustParseAddr("10.43.0.54"),
	}}

	addresses, err := transport.resolveMXAddresses(t.Context(), "mx.example.test", "0.0.0.0", true)

	require.NoError(t, err)
	assert.Equal(t, []netip.Addr{netip.MustParseAddr("10.43.0.54")}, addresses)
}
