package ippool

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

func TestCreateAddressRejectsAnInvalidAddress(t *testing.T) {
	svc := newService(t, &fakeStore{})
	_, err := svc.CreateAddress(context.Background(), uuid.New(), AddressInput{Address: "not-an-ip"})
	var invalid *api.ValidationError
	assert.ErrorAs(t, err, &invalid)
}

func TestCreateAddressRequiresAPool(t *testing.T) {
	svc := newService(t, &fakeStore{poolErr: pgx.ErrNoRows})
	_, err := svc.CreateAddress(context.Background(), uuid.New(), AddressInput{Address: "203.0.113.10"})
	require.ErrorIs(t, err, ErrPoolNotFound)
}

func TestCreateAddressRefusesADrainingPool(t *testing.T) {
	svc := newService(t, &fakeStore{pool: db.IpPool{Status: poolStatusDraining}})
	_, err := svc.CreateAddress(context.Background(), uuid.New(), AddressInput{Address: "203.0.113.10"})
	require.ErrorIs(t, err, ErrPoolNotWritable)
}

func TestCreateAddressRefusesAnAddressInAnotherPool(t *testing.T) {
	other := uuid.New()
	store := &fakeStore{
		pool:    db.IpPool{Status: poolStatusActive},
		address: db.IpAddress{ID: uuid.New(), IpAddress: netip.MustParseAddr("203.0.113.10"), PoolID: pgtype.UUID{Bytes: other, Valid: true}},
	}
	svc := newService(t, store)
	_, err := svc.CreateAddress(context.Background(), uuid.New(), AddressInput{Address: "203.0.113.10"})
	require.ErrorIs(t, err, ErrAddressConflict)
}

func TestCreateAddressPlacesAnAgentReportedAddress(t *testing.T) {
	poolID, addressID := uuid.New(), uuid.New()
	store := &fakeStore{
		pool:    db.IpPool{ID: poolID, Status: poolStatusActive},
		address: db.IpAddress{ID: addressID, IpAddress: netip.MustParseAddr("203.0.113.10"), Status: addressStatusProvisioning},
	}
	svc := newService(t, store)

	created, err := svc.CreateAddress(context.Background(), poolID, AddressInput{Address: "203.0.113.10"})
	require.NoError(t, err)
	assert.Nil(t, store.reported, "an address an agent reported is not reported again")
	require.NotNil(t, store.assigned)
	assert.Equal(t, addressID, store.assigned.ID)
	assert.Equal(t, poolID, store.assigned.PoolID)
	assert.True(t, created.PoolID.Valid)
}

func TestCreateAddressRegistersANewAddressWithoutAnAgent(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{
		pool:             db.IpPool{ID: poolID, Status: poolStatusProvisioning},
		addressByAddrErr: pgx.ErrNoRows,
		address:          db.IpAddress{ID: uuid.New(), IpAddress: netip.MustParseAddr("203.0.113.11"), Status: addressStatusProvisioning},
	}
	svc := newService(t, store)

	_, err := svc.CreateAddress(context.Background(), poolID, AddressInput{Address: "203.0.113.11"})
	require.NoError(t, err)
	require.NotNil(t, store.reported)
	assert.False(t, store.reported.AgentID.Valid, "an operator-created address has no agent until one reports it")
	assert.Equal(t, netip.MustParseAddr("203.0.113.11"), store.reported.IpAddress)
	require.NotNil(t, store.assigned)
}

func TestCreateAddressChargesTheDedicatedAddressQuota(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{
		pool:         db.IpPool{ID: poolID, Status: poolStatusActive},
		leasesByPool: []db.DedicatedIpLease{{TenantID: uuid.New(), PoolID: poolID, Ref: "pool"}},
		address:      db.IpAddress{ID: uuid.New(), IpAddress: netip.MustParseAddr("203.0.113.12"), Status: addressStatusProvisioning},
		quotas:       db.GetEffectiveTenantQuotasRow{MaxDedicatedIpLeases: -1, MaxDedicatedIpAddresses: 1},
		usage:        db.GetTenantQuotaUsageRow{DedicatedIpAddresses: 1},
	}
	svc := newService(t, store)
	_, err := svc.CreateAddress(context.Background(), poolID, AddressInput{Address: "203.0.113.12"})
	require.ErrorIs(t, err, ErrQuotaExceeded)
	assert.Nil(t, store.assigned, "a refused address is never placed")
}

func TestSetAddressStatusGatesActivationOnReportedFacts(t *testing.T) {
	poolID, addressID := uuid.New(), uuid.New()
	store := &fakeStore{
		pool:    db.IpPool{ID: poolID, Status: poolStatusActive},
		address: db.IpAddress{ID: addressID, Status: addressStatusProvisioning},
	}
	svc := newService(t, store)

	_, err := svc.SetAddressStatus(context.Background(), poolID, addressID, addressStatusActive)
	require.ErrorIs(t, err, ErrAddressActivationGate, "an address with no agent, PTR, or check cannot become active")

	ptr := "mail.example.test"
	store.address.AgentID = pgtype.UUID{Bytes: uuid.New(), Valid: true}
	store.address.PtrHostname = &ptr
	store.address.FcrdnsCheckedAt = pgtype.Timestamptz{Time: time.Now(), Valid: true}
	store.address.Status = addressStatusActive
	updated, err := svc.SetAddressStatus(context.Background(), poolID, addressID, addressStatusActive)
	require.NoError(t, err)
	assert.Equal(t, addressStatusActive, updated.Status)
	require.NotNil(t, store.statusParams)
	assert.Nil(t, store.statusParams.PauseReason)
}

func TestSetAddressStatusPausesWithAReason(t *testing.T) {
	poolID, addressID := uuid.New(), uuid.New()
	store := &fakeStore{
		pool:    db.IpPool{ID: poolID, Status: poolStatusActive},
		address: db.IpAddress{ID: addressID, Status: addressStatusActive},
	}
	svc := newService(t, store)
	_, err := svc.SetAddressStatus(context.Background(), poolID, addressID, addressStatusPaused)
	require.NoError(t, err)
	require.NotNil(t, store.statusParams)
	require.NotNil(t, store.statusParams.PauseReason)
	assert.Equal(t, defaultPauseReason, *store.statusParams.PauseReason)
}

func TestSetAddressStatusMapsTheLastActiveAddressGuard(t *testing.T) {
	poolID, addressID := uuid.New(), uuid.New()
	store := &fakeStore{
		pool:      db.IpPool{ID: poolID, Status: poolStatusActive},
		address:   db.IpAddress{ID: addressID, Status: addressStatusActive},
		statusErr: checkViolation(constraintActiveIPPoolNeedsAddress),
	}
	svc := newService(t, store)
	_, err := svc.SetAddressStatus(context.Background(), poolID, addressID, addressStatusPaused)
	require.ErrorIs(t, err, ErrAddressStateConflict)
}

func TestSetAddressStatusRefusesActivationInADrainingPool(t *testing.T) {
	poolID, addressID := uuid.New(), uuid.New()
	svc := newService(t, &fakeStore{
		pool:    db.IpPool{ID: poolID, Status: poolStatusDraining},
		address: db.IpAddress{ID: addressID, Status: addressStatusPaused},
	})
	_, err := svc.SetAddressStatus(context.Background(), poolID, addressID, addressStatusActive)
	require.ErrorIs(t, err, ErrAddressStateConflict)
}

func TestDeleteAddressNeedsAPausedAddress(t *testing.T) {
	poolID, addressID := uuid.New(), uuid.New()
	store := &fakeStore{address: db.IpAddress{ID: addressID, Status: addressStatusActive}}
	svc := newService(t, store)
	require.ErrorIs(t, svc.DeleteAddress(context.Background(), poolID, addressID), ErrAddressDeleteConflict)

	store.address.Status = addressStatusPaused
	require.NoError(t, svc.DeleteAddress(context.Background(), poolID, addressID))

	store.deleteAddrErr = pgx.ErrNoRows
	require.ErrorIs(t, svc.DeleteAddress(context.Background(), poolID, addressID), ErrAddressDeleteConflict)
}

func TestSetAddressReputationIsNotStored(t *testing.T) {
	poolID, addressID := uuid.New(), uuid.New()
	svc := newService(t, &fakeStore{address: db.IpAddress{ID: addressID}})
	require.ErrorIs(t, svc.SetAddressReputation(context.Background(), poolID, addressID), ErrReputationNotStored)

	svc = newService(t, &fakeStore{addressByPoolErr: pgx.ErrNoRows})
	require.ErrorIs(t, svc.SetAddressReputation(context.Background(), poolID, addressID), ErrAddressNotFound)
}

func TestListAddressesBindsTheCursorToThePool(t *testing.T) {
	poolID := uuid.New()
	store := &fakeStore{}
	svc := newService(t, store)
	page, err := api.ParsePage(10, "", poolID.String(), 1, false)
	require.NoError(t, err)
	page.Cursor = []string{"not-a-uuid"}
	_, err = svc.ListAddresses(context.Background(), poolID, page)
	require.ErrorIs(t, err, api.ErrInvalidPageToken)

	page.Cursor = []string{uuid.New().String()}
	_, err = svc.ListAddresses(context.Background(), poolID, page)
	require.NoError(t, err)
	require.NotNil(t, store.addressParams)
	assert.True(t, store.addressParams.HasCursor)
	assert.Equal(t, pgtype.UUID{Bytes: poolID, Valid: true}, store.addressParams.PoolID)
}

func TestListUnassignedReturnsReportedAddressesNoPoolHolds(t *testing.T) {
	store := &fakeStore{unassigned: []db.IpAddress{{ID: uuid.New(), IpAddress: netip.MustParseAddr("203.0.113.50")}}}
	svc := newService(t, store)
	rows, err := svc.ListUnassigned(context.Background())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.False(t, rows[0].PoolID.Valid)
}
