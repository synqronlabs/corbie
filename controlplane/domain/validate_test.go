package domain

import (
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Ported from mxRaven's domain_operations_test.go.
func TestNormalizeDMARCReportAddress(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		domain  string
		want    string
		wantErr bool
	}{
		{name: "plain address is lowercased", value: "DMARC@Avengers.COM", domain: "avengers.com", want: "DMARC@avengers.com"},
		{name: "quoted local part keeps its quotes", value: `"dmarc reports"@Avengers.com`, domain: "avengers.com", want: `"dmarc reports"@avengers.com`},
		{name: "display name is rejected", value: "DMARC Reports <dmarc@avengers.com>", domain: "avengers.com", wantErr: true},
		{name: "foreign domain is rejected", value: "dmarc@example.com", domain: "avengers.com", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			normalized, err := normalizeDMARCReportAddress(test.value, test.domain)
			if test.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, normalized)
			assert.Equal(t, test.want, *normalized)
		})
	}
}

func TestNormalizeDMARCReportAddressEmptyIsUnset(t *testing.T) {
	normalized, err := normalizeDMARCReportAddress("  ", "avengers.com")
	require.NoError(t, err)
	assert.Nil(t, normalized)
}

func TestNormalizeDomainName(t *testing.T) {
	got, err := normalizeDomainName("  Mail.Example.COM. ")
	require.NoError(t, err)
	assert.Equal(t, "mail.example.com", got)

	for name, value := range map[string]string{
		"blank":           " ",
		"localhost":       "localhost",
		"wildcard":        "*.example.com",
		"too long":        strings.Repeat("a.", 127) + "com",
		"IP address":      "192.0.2.1",
		"one label":       "example",
		"empty label":     "a..example.com",
		"long label":      strings.Repeat("a", 64) + ".com",
		"leading hyphen":  "-a.example.com",
		"invalid rune":    "ex_ample.com",
		"non-ASCII label": "exämple.com",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := normalizeDomainName(value)
			require.Error(t, err)
		})
	}
}

func TestNormalizeGrants(t *testing.T) {
	a, b := uuid.MustParse("00000000-0000-7000-8000-000000000002"), uuid.MustParse("00000000-0000-7000-8000-000000000001")
	grants, err := normalizeGrants([]Grant{{DomainID: a, SubdomainScope: " Include_Subdomains "}, {DomainID: b}})
	require.NoError(t, err)
	assert.Equal(t, []Grant{{DomainID: b, SubdomainScope: scopeExact}, {DomainID: a, SubdomainScope: scopeIncludeSubdomains}}, grants,
		"grants are sorted by domain, scopes are normalized, and exact is the default")

	for name, requests := range map[string][]Grant{
		"nil domain":    {{DomainID: uuid.Nil}},
		"repeated":      {{DomainID: a}, {DomainID: a}},
		"unknown scope": {{DomainID: a, SubdomainScope: "wildcard"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := normalizeGrants(requests)
			require.Error(t, err)
		})
	}
}
