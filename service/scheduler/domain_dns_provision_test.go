// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
	reconcile "corbie.sh/jobs"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func TestDomainDNSProvisionSkipsInboundOnlyDomain(t *testing.T) {
	domainID := uuid.New()
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetDomain(mock.Anything, domainID).Return(db.Domain{ID: domainID, SendingEnabled: false}, nil).Once()
	payload, err := json.Marshal(domainDNSProvisionJobPayload{DomainID: domainID.String()})
	require.NoError(t, err)
	driver := &domainDNSProvisionDriver{queries: queries}

	err = driver.ProcessJob(t.Context(), db.WorkflowJob{JobType: reconcile.JobTypeDomainDNSProvision, Payload: payload})

	require.NoError(t, err)
}

type fakeDomainKeyProvisioner struct {
	keys   map[string]string
	getErr error
	put    []secrets.DKIMKeyPairSet
}

func (f *fakeDomainKeyProvisioner) GetDKIMPrivateKeys(context.Context, uuid.UUID, uuid.UUID) (map[string]string, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.keys, nil
}

func (f *fakeDomainKeyProvisioner) PutDKIMKeys(_ context.Context, _ uuid.UUID, _ uuid.UUID, keys secrets.DKIMKeyPairSet) error {
	f.put = append(f.put, keys)
	f.keys = map[string]string{
		"s1_private_key": keys.Selector1PrivateKeyPEM,
		"s2_private_key": keys.Selector2PrivateKeyPEM,
	}
	return nil
}

func TestDomainDNSProvisionEnsureDKIMKeysUsesExistingKeys(t *testing.T) {
	s1PrivateKey, s1TXT := testDKIMMaterial(t)
	s2PrivateKey, s2TXT := testDKIMMaterial(t)
	keyStore := &fakeDomainKeyProvisioner{
		keys: map[string]string{
			"s1_private_key": s1PrivateKey,
			"s2_private_key": s2PrivateKey,
		},
	}
	driver := &domainDNSProvisionDriver{keyStore: keyStore}

	keys, err := driver.ensureDKIMKeys(t.Context(), db.Domain{
		TenantID:   uuid.New(),
		DomainName: "example.com",
	})

	require.NoError(t, err)
	assert.Equal(t, s1PrivateKey, keys.Selector1PrivateKeyPEM)
	assert.Equal(t, s2PrivateKey, keys.Selector2PrivateKeyPEM)
	assert.Equal(t, s1TXT, keys.Selector1TXT)
	assert.Equal(t, s2TXT, keys.Selector2TXT)
	assert.Empty(t, keyStore.put)
}

func TestDomainDNSProvisionEnsureDKIMKeysRepairsMissingKeys(t *testing.T) {
	keyStore := &fakeDomainKeyProvisioner{getErr: secrets.ErrNotFound}
	driver := &domainDNSProvisionDriver{keyStore: keyStore}

	keys, err := driver.ensureDKIMKeys(t.Context(), db.Domain{
		TenantID:   uuid.New(),
		DomainName: "example.com",
	})

	require.NoError(t, err)
	require.Len(t, keyStore.put, 1)
	assert.NotEmpty(t, keys.Selector1PrivateKeyPEM)
	assert.NotEmpty(t, keys.Selector2PrivateKeyPEM)
	assert.NotEmpty(t, keys.Selector1TXT)
	assert.NotEmpty(t, keys.Selector2TXT)
}

func TestDomainDNSProvisionEnsureDKIMKeysDoesNotReplaceOnReadFailure(t *testing.T) {
	keyStore := &fakeDomainKeyProvisioner{getErr: errors.New("vault unavailable")}
	driver := &domainDNSProvisionDriver{keyStore: keyStore}

	_, err := driver.ensureDKIMKeys(t.Context(), db.Domain{ID: uuid.New(), TenantID: uuid.New(), DomainName: "example.com"})
	require.Error(t, err)
	assert.Empty(t, keyStore.put)
}

func TestControlPlaneDNSConfigIncludesInboundSMTPHostname(t *testing.T) {
	resolved := controlPlaneDNSConfig(config.ControlPlaneDNS{
		PlatformZone:        "dns.example.test",
		InboundSMTPHostname: "smtp.example.test",
		RecordTTLSeconds:    600,
	})

	assert.Equal(t, "smtp.example.test", resolved.InboundSMTPHostname)
	assert.Equal(t, uint32(600), resolved.RecordTTL)
}
