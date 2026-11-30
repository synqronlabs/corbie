package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"corbie.sh/config"
	controlplane "corbie.sh/controlplane"
	reconcile "corbie.sh/jobs"
	secretstore "corbie.sh/secrets"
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
	put    []controlplane.DKIMKeyPairSet
}

func (f *fakeDomainKeyProvisioner) GetDKIMPrivateKeys(context.Context, uuid.UUID, uuid.UUID) (map[string]string, error) {
	if f.getErr != nil {
		return nil, f.getErr
	}
	return f.keys, nil
}

func (f *fakeDomainKeyProvisioner) PutDKIMKeys(_ context.Context, _ uuid.UUID, _ uuid.UUID, keys controlplane.DKIMKeyPairSet) error {
	f.put = append(f.put, keys)
	f.keys = map[string]string{
		"mxr1_private_key": keys.MXR1PrivateKeyPEM,
		"mxr2_private_key": keys.MXR2PrivateKeyPEM,
	}
	return nil
}

func TestDomainDNSProvisionEnsureDKIMKeysUsesExistingKeys(t *testing.T) {
	mxr1PrivateKey, mxr1TXT := testDKIMMaterial(t)
	mxr2PrivateKey, mxr2TXT := testDKIMMaterial(t)
	keyStore := &fakeDomainKeyProvisioner{
		keys: map[string]string{
			"mxr1_private_key": mxr1PrivateKey,
			"mxr2_private_key": mxr2PrivateKey,
		},
	}
	driver := &domainDNSProvisionDriver{keyStore: keyStore}

	keys, err := driver.ensureDKIMKeys(t.Context(), db.Domain{
		TenantID:   uuid.New(),
		DomainName: "example.com",
	})

	require.NoError(t, err)
	assert.Equal(t, mxr1PrivateKey, keys.MXR1PrivateKeyPEM)
	assert.Equal(t, mxr2PrivateKey, keys.MXR2PrivateKeyPEM)
	assert.Equal(t, mxr1TXT, keys.MXR1TXT)
	assert.Equal(t, mxr2TXT, keys.MXR2TXT)
	assert.Empty(t, keyStore.put)
}

func TestDomainDNSProvisionEnsureDKIMKeysRepairsMissingKeys(t *testing.T) {
	keyStore := &fakeDomainKeyProvisioner{getErr: secretstore.ErrNotFound}
	driver := &domainDNSProvisionDriver{keyStore: keyStore}

	keys, err := driver.ensureDKIMKeys(t.Context(), db.Domain{
		TenantID:   uuid.New(),
		DomainName: "example.com",
	})

	require.NoError(t, err)
	require.Len(t, keyStore.put, 1)
	assert.NotEmpty(t, keys.MXR1PrivateKeyPEM)
	assert.NotEmpty(t, keys.MXR2PrivateKeyPEM)
	assert.NotEmpty(t, keys.MXR1TXT)
	assert.NotEmpty(t, keys.MXR2TXT)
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
