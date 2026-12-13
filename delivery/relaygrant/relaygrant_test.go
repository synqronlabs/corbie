// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package relaygrant

import (
	"bytes"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
)

var (
	keyA = bytes.Repeat([]byte("a"), 32)
	keyB = bytes.Repeat([]byte("b"), 32)
)

func testGrant() Grant {
	return Grant{TenantID: uuid.New(), RelayRef: "relay-primary", TaskID: uuid.New().String(), Expires: time.Unix(1_800_000_000, 0).UTC()}
}

func TestSignThenVerify(t *testing.T) {
	signer, err := NewSigner(Keys{ActiveKID: "a", Keys: map[string][]byte{"a": keyA}})
	require.NoError(t, err)
	grant := testGrant()

	signed, err := signer.Sign(grant)
	require.NoError(t, err)
	got, err := signer.Verify(signed, grant.Expires.Add(-time.Second))
	require.NoError(t, err)
	assert.Equal(t, grant, got)
}

func TestVerifyRefusesAnExpiredGrant(t *testing.T) {
	signer, err := NewSigner(Keys{ActiveKID: "a", Keys: map[string][]byte{"a": keyA}})
	require.NoError(t, err)
	grant := testGrant()
	signed, err := signer.Sign(grant)
	require.NoError(t, err)

	_, err = signer.Verify(signed, grant.Expires)
	require.ErrorIs(t, err, ErrInvalid)
}

func TestVerifyRefusesAChangedGrant(t *testing.T) {
	signer, err := NewSigner(Keys{ActiveKID: "a", Keys: map[string][]byte{"a": keyA}})
	require.NoError(t, err)
	grant := testGrant()
	signed, err := signer.Sign(grant)
	require.NoError(t, err)

	other := grant
	other.TenantID = uuid.New()
	forged, err := signer.Sign(other)
	require.NoError(t, err)
	tampered := &events.SignedRelayGrant{Grant: forged.GetGrant(), Kid: signed.GetKid(), Mac: signed.GetMac()}
	_, err = signer.Verify(tampered, grant.Expires.Add(-time.Hour))
	require.ErrorIs(t, err, ErrInvalid, "a MAC covers only its own grant")

	_, err = signer.Verify(&events.SignedRelayGrant{Grant: signed.GetGrant(), Kid: "missing", Mac: signed.GetMac()}, grant.Expires.Add(-time.Hour))
	require.ErrorIs(t, err, ErrInvalid)
	_, err = signer.Verify(nil, grant.Expires.Add(-time.Hour))
	require.ErrorIs(t, err, ErrInvalid)
}

func TestARotatedRingVerifiesOldGrants(t *testing.T) {
	old, err := NewSigner(Keys{ActiveKID: "a", Keys: map[string][]byte{"a": keyA}})
	require.NoError(t, err)
	grant := testGrant()
	signed, err := old.Sign(grant)
	require.NoError(t, err)

	rotated, err := NewSigner(Keys{ActiveKID: "b", Keys: map[string][]byte{"a": keyA, "b": keyB}})
	require.NoError(t, err)
	_, err = rotated.Verify(signed, grant.Expires.Add(-time.Hour))
	require.NoError(t, err)
	fresh, err := rotated.Sign(grant)
	require.NoError(t, err)
	assert.Equal(t, "b", fresh.GetKid())
	_, err = old.Verify(fresh, grant.Expires.Add(-time.Hour))
	require.ErrorIs(t, err, ErrInvalid, "a ring without the key refuses its grants")
}

func TestNewSignerRefusesABadRing(t *testing.T) {
	_, err := NewSigner(Keys{ActiveKID: "a", Keys: map[string][]byte{"b": keyB}})
	require.Error(t, err)
	_, err = NewSigner(Keys{ActiveKID: "a", Keys: map[string][]byte{"a": []byte("short")}})
	require.Error(t, err)
}

func TestSignRefusesAnIncompleteGrant(t *testing.T) {
	signer, err := NewSigner(Keys{ActiveKID: "a", Keys: map[string][]byte{"a": keyA}})
	require.NoError(t, err)
	_, err = signer.Sign(Grant{TenantID: uuid.New(), RelayRef: "relay", Expires: time.Now()})
	require.Error(t, err)
}

func TestGrantEncodingIsAProto(t *testing.T) {
	signer, err := NewSigner(Keys{ActiveKID: "a", Keys: map[string][]byte{"a": keyA}})
	require.NoError(t, err)
	grant := testGrant()
	signed, err := signer.Sign(grant)
	require.NoError(t, err)
	var decoded events.RelayGrant
	require.NoError(t, proto.Unmarshal(signed.GetGrant(), &decoded))
	assert.Equal(t, grant.RelayRef, decoded.GetRelayRef())
}
