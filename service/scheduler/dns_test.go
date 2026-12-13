// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"net"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/dkim"

	"corbie.sh/config"
	reconcile "corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func TestDNSVerificationSkipsInboundOnlyDomain(t *testing.T) {
	domainID := uuid.New()
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetDomain(mock.Anything, domainID).Return(db.Domain{ID: domainID, SendingEnabled: false}, nil).Once()
	payload, err := json.Marshal(dnsVerificationJobPayload{DomainID: domainID.String()})
	require.NoError(t, err)
	driver := &dnsVerificationDriver{queries: queries}

	err = driver.ProcessJob(t.Context(), db.WorkflowJob{JobType: reconcile.JobTypeDomainDNSVerify, Payload: payload})

	require.NoError(t, err)
}

type fakeDNSChecker struct {
	cnames map[string]string
	mxs    map[string][]*net.MX
	txts   map[string][]string
}

type fakeDomainKeyReader struct {
	keys map[string]string
}

func (f *fakeDomainKeyReader) GetDKIMPrivateKeys(context.Context, uuid.UUID, uuid.UUID) (map[string]string, error) {
	return f.keys, nil
}

func (f *fakeDNSChecker) LookupCNAME(_ context.Context, host string) (string, error) {
	value, ok := f.cnames[host]
	if !ok {
		return "", &net.DNSError{IsNotFound: true}
	}
	return value, nil
}

func (f *fakeDNSChecker) LookupMX(_ context.Context, host string) ([]*net.MX, error) {
	value, ok := f.mxs[host]
	if !ok {
		return nil, &net.DNSError{IsNotFound: true}
	}
	return value, nil
}

func (f *fakeDNSChecker) LookupTXT(_ context.Context, host string) ([]string, error) {
	value, ok := f.txts[host]
	if !ok {
		return nil, &net.DNSError{IsNotFound: true}
	}
	return value, nil
}

func TestDNSVerificationDriverVerifyDomainVerified(t *testing.T) {
	s1PrivateKey, s1TXT := testDKIMMaterial(t)
	s2PrivateKey, s2TXT := testDKIMMaterial(t)

	driver := &dnsVerificationDriver{
		dns: config.ControlPlaneDNS{
			PlatformZone:        "corbie.test",
			InboundSMTPHostname: "smtp.corbie.test",
		},
		dnsChecker: &fakeDNSChecker{
			cnames: map[string]string{
				"bounces.example.com":       "tok123.bounces.corbie.test.",
				"s1._domainkey.example.com": "tok123.s1._domainkey.dkim.corbie.test.",
				"s2._domainkey.example.com": "tok123.s2._domainkey.dkim.corbie.test.",
			},
			txts: map[string][]string{
				"tok123.bounces.corbie.test":            {"v=spf1 ip4:192.0.2.100 -all"},
				"tok123.s1._domainkey.dkim.corbie.test": {s1TXT},
				"tok123.s2._domainkey.dkim.corbie.test": {s2TXT},
				"_dmarc.example.com":                    {"v=DMARC1; p=reject"},
			},
			mxs: map[string][]*net.MX{
				"tok123.bounces.corbie.test": {{Host: "smtp.corbie.test.", Pref: 10}},
			},
		},
		domainKeys: &fakeDomainKeyReader{
			keys: map[string]string{
				"s1_private_key": s1PrivateKey,
				"s2_private_key": s2PrivateKey,
			},
		},
	}

	status := "pending"
	result, err := driver.verifyDomain(t.Context(), db.Domain{
		ID:                uuid.New(),
		TenantID:          uuid.New(),
		DomainName:        "example.com",
		VerificationToken: "tok123",
		Status:            &status,
	})
	require.NoError(t, err)
	assert.True(t, result.SPFVerified)
	assert.True(t, result.DKIMActiveVerified)
	assert.True(t, result.DKIMStagingVerified)
	assert.True(t, result.DKIMVerified)
	assert.True(t, result.DMARCVerified)
	assert.Equal(t, "verified", result.Status)
}

func TestDNSVerificationDriverVerifyDomainSuspendsRegression(t *testing.T) {
	s1PrivateKey, s1TXT := testDKIMMaterial(t)
	s2PrivateKey, _ := testDKIMMaterial(t)

	driver := &dnsVerificationDriver{
		dns: config.ControlPlaneDNS{
			PlatformZone:        "corbie.test",
			InboundSMTPHostname: "smtp.corbie.test",
		},
		dnsChecker: &fakeDNSChecker{
			cnames: map[string]string{
				"bounces.example.com":       "tok123.bounces.corbie.test.",
				"s1._domainkey.example.com": "tok123.s1._domainkey.dkim.corbie.test.",
			},
			txts: map[string][]string{
				"tok123.bounces.corbie.test":            {"v=spf1 ip4:192.0.2.100 -all"},
				"tok123.s1._domainkey.dkim.corbie.test": {s1TXT},
				"_dmarc.example.com":                    {"v=DMARC1; p=reject"},
			},
			mxs: map[string][]*net.MX{
				"tok123.bounces.corbie.test": {{Host: "smtp.corbie.test.", Pref: 10}},
			},
		},
		domainKeys: &fakeDomainKeyReader{
			keys: map[string]string{
				"s1_private_key": s1PrivateKey,
				"s2_private_key": s2PrivateKey,
			},
		},
	}

	status := "verified"
	result, err := driver.verifyDomain(t.Context(), db.Domain{
		ID:                uuid.New(),
		TenantID:          uuid.New(),
		DomainName:        "example.com",
		VerificationToken: "tok123",
		Status:            &status,
	})
	require.NoError(t, err)
	assert.True(t, result.SPFVerified)
	assert.True(t, result.DKIMActiveVerified)
	assert.False(t, result.DKIMStagingVerified)
	assert.False(t, result.DKIMVerified)
	assert.True(t, result.DMARCVerified)
	assert.Equal(t, "suspended", result.Status)
}

func TestHasValidEffectiveSPFAcceptsGeneratedMembershipRecord(t *testing.T) {
	assert.True(t, hasValidEffectiveSPF([]string{
		"v=spf1 exists:%{ir}.ip._spf.corbie.test exists:%{i3r}.net24._spf.corbie.test -all",
	}))
}

func TestHasExpectedMXRequiresOnlyConfiguredPriorityTenTarget(t *testing.T) {
	tests := []struct {
		name    string
		records []*net.MX
		want    bool
	}{
		{name: "expected", records: []*net.MX{{Host: "SMTP.corbie.TEST.", Pref: 10}}, want: true},
		{name: "wrong priority", records: []*net.MX{{Host: "smtp.corbie.test.", Pref: 20}}},
		{name: "wrong target", records: []*net.MX{{Host: "other.corbie.test.", Pref: 10}}},
		{name: "additional exchanger", records: []*net.MX{{Host: "smtp.corbie.test.", Pref: 10}, {Host: "other.corbie.test.", Pref: 20}}},
		{name: "missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, hasExpectedMX(tt.records, "smtp.corbie.test", 10))
		})
	}
}

func TestValidDMARCRecordRequiresConfiguredReportAddress(t *testing.T) {
	assert.True(t, validDMARCRecord("v=DMARC1; p=quarantine", ""))
	assert.True(t, validDMARCRecord(
		"v=DMARC1; p=reject; rua=mailto:reports@example.com,mailto:other@example.com",
		"reports@example.com",
	))
	assert.False(t, validDMARCRecord(
		"v=DMARC1; p=quarantine; rua=mailto:other@example.com",
		"reports@example.com",
	))
}

func testDKIMMaterial(t *testing.T) (string, string) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)

	privateKeyPEM := string(pem.EncodeToMemory(&pem.Block{
		Type:  "RSA PRIVATE KEY",
		Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))
	txt, err := (&dkim.Record{
		Version:   "DKIM1",
		Key:       "rsa",
		PublicKey: &key.PublicKey,
	}).ToTXT()
	require.NoError(t, err)

	return privateKeyPEM, txt
}

type recordingLookup struct{ names []string }

func (r *recordingLookup) LookupCNAME(_ context.Context, host string) (string, error) {
	r.names = append(r.names, host)
	return host, nil
}

func (r *recordingLookup) LookupMX(_ context.Context, name string) ([]*net.MX, error) {
	r.names = append(r.names, name)
	return nil, nil
}

func (r *recordingLookup) LookupTXT(_ context.Context, name string) ([]string, error) {
	r.names = append(r.names, name)
	return nil, nil
}

// A relative name would be tried under the pod's search domains first, and one of them answered
// every TXT query with another organization's DMARC record, so verification never passed.
func TestNetDNSCheckerLooksUpAbsoluteNames(t *testing.T) {
	ctx := context.Background()
	lookup := &recordingLookup{}
	checker := &netResolverDNSChecker{resolver: lookup}

	_, err := checker.LookupCNAME(ctx, "bounces.example.test")
	require.NoError(t, err)
	_, err = checker.LookupTXT(ctx, "token.bounces.corbie.mx.")
	require.NoError(t, err)
	_, err = checker.LookupMX(ctx, "token.bounces.corbie.mx")
	require.NoError(t, err)

	assert.Equal(t, []string{"bounces.example.test.", "token.bounces.corbie.mx.", "token.bounces.corbie.mx."}, lookup.names)
}
