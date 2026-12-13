// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package dns

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/dns/etcd"
)

type fakeKV struct {
	applied []etcd.Op
	deleted []string
	entries []etcd.Entry
}

func (f *fakeKV) Put(context.Context, string, string) error { return nil }
func (f *fakeKV) Delete(context.Context, string) error      { return nil }
func (f *fakeKV) DeletePrefix(_ context.Context, prefix string) error {
	f.deleted = append(f.deleted, prefix)
	return nil
}
func (f *fakeKV) ListPrefix(context.Context, string) ([]etcd.Entry, error) {
	return append([]etcd.Entry(nil), f.entries...), nil
}
func (f *fakeKV) Apply(_ context.Context, ops []etcd.Op) error {
	f.applied = append(f.applied, ops...)
	return nil
}
func (f *fakeKV) PutIfRevision(context.Context, string, string, int64) (bool, error) {
	return true, nil
}

func TestKeyForName_ReversesLabelsUnderPrefix(t *testing.T) {
	key, err := KeyForName("abc123.s1._domainkey.dkim.corbie.test", Config{
		PathPrefix: "/skydns",
	})
	require.NoError(t, err)

	assert.Equal(t, "/skydns/test/corbie/dkim/_domainkey/s1/abc123", key)
}

func TestTXT_EncodesSkyDNSServiceRecord(t *testing.T) {
	ops, err := TXT("abc123.bounces.corbie.test", "spf", "v=spf1 ip4:192.0.2.100 -all", 600, Config{})
	require.NoError(t, err)
	require.Len(t, ops, 1)

	assert.Equal(t, etcd.OpPut, ops[0].Type)
	assert.Equal(t, "/skydns/test/corbie/bounces/abc123/spf", ops[0].Key)

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(ops[0].Value), &got))
	assert.Equal(t, "v=spf1 ip4:192.0.2.100 -all", got["text"])
	assert.Equal(t, float64(600), got["ttl"])
}

func TestMX_EncodesSkyDNSServiceRecord(t *testing.T) {
	ops, err := MX("abc123.bounces.corbie.test", "smtp.corbie.test", 10, 600, Config{})
	require.NoError(t, err)
	require.Len(t, ops, 1)

	assert.Equal(t, "/skydns/test/corbie/bounces/abc123/mx", ops[0].Key)

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(ops[0].Value), &got))
	assert.Equal(t, "smtp.corbie.test.", got["host"])
	assert.Equal(t, float64(10), got["priority"])
	assert.True(t, got["mail"].(bool))
	assert.Equal(t, float64(600), got["ttl"])
}

func TestPTR_UsesReverseDNSPath(t *testing.T) {
	ops, err := PTR("192.0.2.100", "mta-01.corbie.test", 300, Config{})
	require.NoError(t, err)
	require.Len(t, ops, 1)

	assert.Equal(t, "/skydns/arpa/in-addr/192/0/2/100/ptr", ops[0].Key)

	var got map[string]any
	require.NoError(t, json.Unmarshal([]byte(ops[0].Value), &got))
	assert.Equal(t, "mta-01.corbie.test.", got["host"])
}

func TestPTRName_IPv6(t *testing.T) {
	name, err := PTRName("2001:db8::1")
	require.NoError(t, err)

	assert.Equal(t, "1.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.0.8.b.d.0.1.0.0.2.ip6.arpa", name)
}

func TestSendingDomainProducesOnlyTokenSpecificDKIMRecords(t *testing.T) {
	ops, err := SendingDomain(SendingDomainRecords{
		Token:       "abc123",
		DKIMActive:  "v=DKIM1; k=rsa; p=active",
		DKIMStaging: "v=DKIM1; k=rsa; p=staging",
	}, Config{})
	require.NoError(t, err)
	require.Len(t, ops, 2)

	assert.Equal(t, "/skydns/mx/corbie/dkim/_domainkey/s1/abc123/dkim", ops[0].Key)
	assert.Equal(t, "/skydns/mx/corbie/dkim/_domainkey/s2/abc123/dkim", ops[1].Key)
}

func TestStoreDeleteName_DeletesOwnerChildrenOnly(t *testing.T) {
	kv := &fakeKV{}
	store, err := New(kv, Config{})
	require.NoError(t, err)

	require.NoError(t, store.DeleteName(context.Background(), "abc123.bounces.corbie.test"))

	assert.Equal(t, []string{"/skydns/test/corbie/bounces/abc123/"}, kv.deleted)
}

func TestStoreDeleteSendingDomainDeletesBounceRRSetAndDKIMOwners(t *testing.T) {
	kv := &fakeKV{}
	store, err := New(kv, Config{})
	require.NoError(t, err)

	require.NoError(t, store.DeleteSendingDomain(t.Context(), "abc123"))

	assert.Equal(t, []etcd.Op{
		{Type: etcd.OpDeletePrefix, Key: "/skydns/mx/corbie/bounces/abc123/"},
		{Type: etcd.OpDeletePrefix, Key: "/skydns/mx/corbie/dkim/_domainkey/s1/abc123/"},
		{Type: etcd.OpDeletePrefix, Key: "/skydns/mx/corbie/dkim/_domainkey/s2/abc123/"},
	}, kv.applied)
}

func TestAuthorizedSendingSourceRecordsKeepsCIDRsCompact(t *testing.T) {
	records, err := authorizedSendingSourceRecords([]string{
		"92.4.74.156",
		"11.0.4.0/24",
		"12.0.0.0/22",
	}, Config{})
	require.NoError(t, err)
	require.Len(t, records, 6)

	for _, key := range []string{
		"/skydns/mx/corbie/_spf/ip/92/4/74/156/membership",
		"/skydns/mx/corbie/_spf/net24/11/0/4/membership",
		"/skydns/mx/corbie/_spf/net24/12/0/0/membership",
		"/skydns/mx/corbie/_spf/net24/12/0/1/membership",
		"/skydns/mx/corbie/_spf/net24/12/0/2/membership",
		"/skydns/mx/corbie/_spf/net24/12/0/3/membership",
	} {
		assert.Contains(t, records, key)
	}
}

func TestReconcileAuthorizedSendingSourcesAddsBeforeDeletingStale(t *testing.T) {
	kv := &fakeKV{entries: []etcd.Entry{{
		Key:   "/skydns/mx/corbie/_spf/ip/11/0/0/1/membership",
		Value: `{"host":"127.0.0.2","ttl":300}`,
	}}}
	store, err := New(kv, Config{})
	require.NoError(t, err)

	require.NoError(t, store.ReconcileAuthorizedSendingSources(t.Context(), []string{"92.4.74.156"}))
	require.Len(t, kv.applied, 2)
	assert.Equal(t, etcd.OpPut, kv.applied[0].Type)
	assert.Equal(t, "/skydns/mx/corbie/_spf/ip/92/4/74/156/membership", kv.applied[0].Key)
	assert.Equal(t, etcd.OpDelete, kv.applied[1].Type)
	assert.Equal(t, "/skydns/mx/corbie/_spf/ip/11/0/0/1/membership", kv.applied[1].Key)
}
