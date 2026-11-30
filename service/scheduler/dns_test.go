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

	"github.com/google/uuid"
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
	mxr1PrivateKey, mxr1TXT := testDKIMMaterial(t)
	mxr2PrivateKey, mxr2TXT := testDKIMMaterial(t)

	driver := &dnsVerificationDriver{
		dns: config.ControlPlaneDNS{
			PlatformZone:        "mxraven.email",
			InboundSMTPHostname: "smtp.mxraven.email",
		},
		dnsChecker: &fakeDNSChecker{
			cnames: map[string]string{
				"bounces.example.com":         "tok123.bounces.mxraven.email.",
				"mxr1._domainkey.example.com": "tok123.mxr1._domainkey.dkim.mxraven.email.",
				"mxr2._domainkey.example.com": "tok123.mxr2._domainkey.dkim.mxraven.email.",
			},
			txts: map[string][]string{
				"tok123.bounces.mxraven.email":              {"v=spf1 ip4:192.0.2.100 -all"},
				"tok123.mxr1._domainkey.dkim.mxraven.email": {mxr1TXT},
				"tok123.mxr2._domainkey.dkim.mxraven.email": {mxr2TXT},
				"_dmarc.example.com":                        {"v=DMARC1; p=reject"},
			},
			mxs: map[string][]*net.MX{
				"tok123.bounces.mxraven.email": {{Host: "smtp.mxraven.email.", Pref: 10}},
			},
		},
		domainKeys: &fakeDomainKeyReader{
			keys: map[string]string{
				"mxr1_private_key": mxr1PrivateKey,
				"mxr2_private_key": mxr2PrivateKey,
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
	assert.True(t, result.DKIMMXR1Verified)
	assert.True(t, result.DKIMMXR2Verified)
	assert.True(t, result.DKIMVerified)
	assert.True(t, result.DMARCVerified)
	assert.Equal(t, "verified", result.Status)
}

func TestDNSVerificationDriverVerifyDomainSuspendsRegression(t *testing.T) {
	mxr1PrivateKey, mxr1TXT := testDKIMMaterial(t)
	mxr2PrivateKey, _ := testDKIMMaterial(t)

	driver := &dnsVerificationDriver{
		dns: config.ControlPlaneDNS{
			PlatformZone:        "mxraven.email",
			InboundSMTPHostname: "smtp.mxraven.email",
		},
		dnsChecker: &fakeDNSChecker{
			cnames: map[string]string{
				"bounces.example.com":         "tok123.bounces.mxraven.email.",
				"mxr1._domainkey.example.com": "tok123.mxr1._domainkey.dkim.mxraven.email.",
			},
			txts: map[string][]string{
				"tok123.bounces.mxraven.email":              {"v=spf1 ip4:192.0.2.100 -all"},
				"tok123.mxr1._domainkey.dkim.mxraven.email": {mxr1TXT},
				"_dmarc.example.com":                        {"v=DMARC1; p=reject"},
			},
			mxs: map[string][]*net.MX{
				"tok123.bounces.mxraven.email": {{Host: "smtp.mxraven.email.", Pref: 10}},
			},
		},
		domainKeys: &fakeDomainKeyReader{
			keys: map[string]string{
				"mxr1_private_key": mxr1PrivateKey,
				"mxr2_private_key": mxr2PrivateKey,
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
	assert.True(t, result.DKIMMXR1Verified)
	assert.False(t, result.DKIMMXR2Verified)
	assert.False(t, result.DKIMVerified)
	assert.True(t, result.DMARCVerified)
	assert.Equal(t, "suspended", result.Status)
}

func TestHasValidEffectiveSPFAcceptsGeneratedMembershipRecord(t *testing.T) {
	assert.True(t, hasValidEffectiveSPF([]string{
		"v=spf1 exists:%{ir}.ip._spf.mxraven.email exists:%{i3r}.net24._spf.mxraven.email -all",
	}))
}

func TestHasExpectedMXRequiresOnlyConfiguredPriorityTenTarget(t *testing.T) {
	tests := []struct {
		name    string
		records []*net.MX
		want    bool
	}{
		{name: "expected", records: []*net.MX{{Host: "SMTP.MXRAVEN.EMAIL.", Pref: 10}}, want: true},
		{name: "wrong priority", records: []*net.MX{{Host: "smtp.mxraven.email.", Pref: 20}}},
		{name: "wrong target", records: []*net.MX{{Host: "other.mxraven.email.", Pref: 10}}},
		{name: "additional exchanger", records: []*net.MX{{Host: "smtp.mxraven.email.", Pref: 10}, {Host: "other.mxraven.email.", Pref: 20}}},
		{name: "missing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, hasExpectedMX(tt.records, "smtp.mxraven.email", 10))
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
