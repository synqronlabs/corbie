// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/delivery/tlspolicy"
)

type fakeTLSPolicy struct {
	policy      tlspolicy.Policy
	policyFound bool
	policyErr   error
	records     []tlspolicy.Record
	daneFound   bool
	daneErr     error
}

func (f fakeTLSPolicy) MTASTS(context.Context, string) (tlspolicy.Policy, bool, error) {
	return f.policy, f.policyFound, f.policyErr
}

func (f fakeTLSPolicy) DANE(context.Context, string, int) ([]tlspolicy.Record, bool, error) {
	return f.records, f.daneFound, f.daneErr
}

func TestMTASTSPolicyFiltersToTheAllowedMXHosts(t *testing.T) {
	transport := &RavenTransport{tlsPolicy: fakeTLSPolicy{
		policy:      tlspolicy.Policy{Mode: tlspolicy.ModeEnforce, MX: map[string]struct{}{"mx1.example.test": {}}},
		policyFound: true,
	}}
	mxs := []*net.MX{{Host: "mx1.example.test."}, {Host: "mx2.example.test."}}

	allowed, enforce := transport.mtaSTSPolicy(context.Background(), "example.test", mxs)
	require.True(t, enforce)
	require.Len(t, allowed, 1)
	assert.Equal(t, "mx1.example.test.", allowed[0].Host)
}

func TestMTASTSPolicyDoesNotEnforceTestingOrMissingPolicies(t *testing.T) {
	transport := &RavenTransport{tlsPolicy: fakeTLSPolicy{
		policy: tlspolicy.Policy{Mode: tlspolicy.ModeTesting}, policyFound: true,
	}}
	_, enforce := transport.mtaSTSPolicy(context.Background(), "example.test", []*net.MX{{Host: "mx.example.test."}})
	assert.False(t, enforce)

	transport.tlsPolicy = fakeTLSPolicy{}
	_, enforce = transport.mtaSTSPolicy(context.Background(), "example.test", []*net.MX{{Host: "mx.example.test."}})
	assert.False(t, enforce)
}

func TestMTASTSPolicyLogsALookupFailureAndDeliversWithoutEnforcement(t *testing.T) {
	logs := &bytes.Buffer{}
	transport := (&RavenTransport{tlsPolicy: fakeTLSPolicy{
		policyErr: errors.New("tlspolicy: fetch https://mta-sts.example.test/.well-known/mta-sts.txt: status 503"),
	}}).WithLogger(slog.New(slog.NewTextHandler(logs, nil)))
	mxs := []*net.MX{{Host: "mx.example.test."}}

	allowed, enforce := transport.mtaSTSPolicy(context.Background(), "example.test", mxs)
	assert.False(t, enforce, "RFC 8461 delivers as though no policy exists when none can be fetched or is cached")
	assert.Nil(t, allowed)
	assert.Contains(t, logs.String(), "level=WARN")
	assert.Contains(t, logs.String(), "recipient_domain=example.test")
	assert.Contains(t, logs.String(), "status 503")
}

func TestMTASTSPolicyMissingPolicyIsNotLogged(t *testing.T) {
	logs := &bytes.Buffer{}
	transport := (&RavenTransport{tlsPolicy: fakeTLSPolicy{}}).WithLogger(slog.New(slog.NewTextHandler(logs, nil)))

	_, enforce := transport.mtaSTSPolicy(context.Background(), "example.test", []*net.MX{{Host: "mx.example.test."}})
	assert.False(t, enforce)
	assert.Empty(t, logs.String())
}

func TestDANERefusesAnUnvalidatedAnswer(t *testing.T) {
	transport := &RavenTransport{tlsPolicy: fakeTLSPolicy{
		records: []tlspolicy.Record{{Usage: 3}}, daneFound: true, daneErr: tlspolicy.ErrDNSSECUnvalidated,
	}}
	_, _, err := transport.daneRecords(context.Background(), "mx.example.test", 25)
	assert.ErrorIs(t, err, tlspolicy.ErrDNSSECUnvalidated)
}

func TestTLSPoolKeySeparatesPolicies(t *testing.T) {
	assert.Equal(t, "|opportunistic", tlsPoolKey(false, nil))
	assert.Equal(t, "|mta-sts", tlsPoolKey(true, nil))
	assert.NotEqual(t, tlsPoolKey(true, nil), tlsPoolKey(true, []tlspolicy.Record{{Usage: 3}}))
}
