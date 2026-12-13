// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhook

import (
	"context"
	"errors"
	"net/netip"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
)

func TestNormalizeTargetURL(t *testing.T) {
	private := fakeResolver{addrs: map[string][]netip.Addr{
		"internal.example": {netip.MustParseAddr("10.0.0.5")},
	}}
	mixed := fakeResolver{addrs: map[string][]netip.Addr{
		"mixed.example": {netip.MustParseAddr("93.184.216.34"), netip.MustParseAddr("10.0.0.5")},
	}}
	unresolved := fakeResolver{err: errors.New("no such host")}

	tests := []struct {
		name         string
		value        string
		resolver     Resolver
		allowPrivate bool
		want         string
		wantErr      string
	}{
		{name: "a public https URL", value: "https://example.com/hooks/risk", resolver: publicResolver(), want: "https://example.com/hooks/risk"},
		{name: "a public address", value: "https://93.184.216.34/hook", resolver: publicResolver(), want: "https://93.184.216.34/hook"},
		{name: "a private address", value: "https://10.1.2.3/hook", resolver: publicResolver(), wantErr: "non-public"},
		{name: "a loopback address", value: "https://127.0.0.1/hook", resolver: publicResolver(), wantErr: "non-public"},
		{name: "a link-local address", value: "https://169.254.169.254/latest/meta-data", resolver: publicResolver(), wantErr: "non-public"},
		{name: "an IPv6 loopback address", value: "https://[::1]/hook", resolver: publicResolver(), wantErr: "non-public"},
		{name: "a name resolving to a private address", value: "https://internal.example/hook", resolver: private, wantErr: "non-public"},
		{name: "a name resolving to a public and a private address", value: "https://mixed.example/hook", resolver: mixed, wantErr: "non-public"},
		{name: "a name that does not resolve", value: "https://nowhere.example/hook", resolver: unresolved, want: "https://nowhere.example/hook"},
		{name: "a private address in development", value: "https://127.0.0.1:8443/control", resolver: publicResolver(), allowPrivate: true, want: "https://127.0.0.1:8443/control"},
		{name: "http", value: "http://example.com/hook", resolver: publicResolver(), wantErr: "must use https"},
		{name: "no scheme", value: "example.com/hook", resolver: publicResolver(), wantErr: "must use https"},
		{name: "empty", value: "   ", resolver: publicResolver(), wantErr: "required"},
		{name: "no host", value: "https://", resolver: publicResolver(), wantErr: "host is required"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			svc := newValidationService(t, tc.resolver, tc.allowPrivate)
			got, err := svc.normalizeTargetURL(context.Background(), tc.value)
			if tc.wantErr != "" {
				require.Error(t, err)
				var invalid *api.ValidationError
				require.ErrorAs(t, err, &invalid)
				assert.Contains(t, invalid.Detail, tc.wantErr)
				require.Len(t, invalid.Fields, 1)
				assert.Equal(t, "/target_url", invalid.Fields[0].Pointer)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestCredentialHeader(t *testing.T) {
	tests := []struct {
		name    string
		header  string
		value   string
		want    string
		wantErr bool
	}{
		{name: "the default", header: "", value: "Bearer sk-123", want: "Authorization"},
		{name: "authorization", header: "authorization", value: "Bearer sk-123", want: "Authorization"},
		{name: "an x- header", header: "x-api-key", value: "sk-123", want: "X-Api-Key"},
		{name: "a cookie", header: "Cookie", value: "a=b", wantErr: true},
		{name: "the host-owned prefix", header: "X-Corbie-Signature", value: "forged", wantErr: true},
		{name: "a line break", header: "Authorization", value: "Bearer a\r\nX-Injected: 1", wantErr: true},
		{name: "an empty value", header: "Authorization", value: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := credentialHeader(tc.header, tc.value)
			if tc.wantErr {
				require.ErrorIs(t, err, ErrInvalidCredential)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestIsReferencedMatchesOnlyTheReferenceTrigger(t *testing.T) {
	assert.True(t, isReferenced(referenceViolation()))
	assert.False(t, isReferenced(&pgconn.PgError{Code: "23505", ConstraintName: constraintReferenced}))
	assert.False(t, isReferenced(errors.New("webhook: delete")))
}
