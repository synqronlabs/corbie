package ippool

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	db "corbie.sh/store/postgres/gen"
)

const (
	addressPageKey            = "platform-ip-addresses"
	constraintAddressUnique   = "ip_addresses_ip_address_key"
	defaultPauseReason        = "paused by operator"
	fcrDNSRecheckPauseReason  = "FCrDNS recheck failed"
	quotaUnlimited            = -1
	addressPlacementIncrement = 1
)

// CreateAddress places an address in a pool. An address an agent already reported keeps its agent,
// PTR, and FCrDNS facts; one nobody reported is registered without an agent, so the report that
// follows fills them in. The contract has no operation to move an address between pools, so an
// address in another pool is a conflict.
func (s *Service) CreateAddress(ctx context.Context, poolID uuid.UUID, in AddressInput) (db.IpAddress, error) {
	address, err := validateAddress(in)
	if err != nil {
		return db.IpAddress{}, err
	}
	pool, err := s.GetPool(ctx, poolID)
	if err != nil {
		return db.IpAddress{}, err
	}
	if pool.Status == poolStatusDraining {
		return db.IpAddress{}, ErrPoolNotWritable
	}
	existing, err := s.store.GetIPAddressByAddress(ctx, address)
	switch {
	case err == nil && placedElsewhere(existing, poolID):
		return db.IpAddress{}, ErrAddressConflict
	case err == nil && existing.PoolID.Valid:
		return existing, nil
	case err == nil:
		return s.placeExisting(ctx, poolID, existing, in)
	case errors.Is(err, pgx.ErrNoRows):
		return s.registerAndPlace(ctx, poolID, address, in)
	default:
		return db.IpAddress{}, fmt.Errorf("ippool: read address: %w", err)
	}
}

// placedElsewhere reports whether the address belongs to a pool other than poolID.
func placedElsewhere(address db.IpAddress, poolID uuid.UUID) bool {
	return address.PoolID.Valid && uuid.UUID(address.PoolID.Bytes) != poolID
}

// placeExisting moves an agent-reported address that no pool holds yet into the pool.
func (s *Service) placeExisting(ctx context.Context, poolID uuid.UUID, address db.IpAddress, in AddressInput) (db.IpAddress, error) {
	var placed db.IpAddress
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		var err error
		placed, err = s.place(ctx, q, poolID, address, in)
		return err
	})
	if err != nil {
		return db.IpAddress{}, err
	}
	return placed, nil
}

// registerAndPlace records an address no agent has reported and places it in the pool.
func (s *Service) registerAndPlace(ctx context.Context, poolID uuid.UUID, address netip.Addr, in AddressInput) (db.IpAddress, error) {
	var placed db.IpAddress
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		created, err := q.ReportIPAddress(ctx, db.ReportIPAddressParams{IpAddress: address})
		if err != nil {
			return fmt.Errorf("ippool: register address: %w", err)
		}
		placed, err = s.place(ctx, q, poolID, created, in)
		return err
	})
	if uniqueOn(err, constraintAddressUnique) {
		return db.IpAddress{}, ErrAddressConflict
	}
	if err != nil {
		return db.IpAddress{}, err
	}
	return placed, nil
}

// place locks the pool and the workspaces that lease it, checks their address quota, and assigns
// the address. The locks serialize placement against a lease or pool change in another request.
func (s *Service) place(ctx context.Context, q db.Querier, poolID uuid.UUID, address db.IpAddress, in AddressInput) (db.IpAddress, error) {
	if _, err := q.LockDedicatedPoolTenantsForIPAddressAssign(ctx, poolID); err != nil {
		return db.IpAddress{}, fmt.Errorf("ippool: lock leased workspaces: %w", err)
	}
	if _, err := q.LockIPPoolForIPAddressAssign(ctx, poolID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.IpAddress{}, ErrPoolNotFound
		}
		return db.IpAddress{}, fmt.Errorf("ippool: lock pool: %w", err)
	}
	if err := s.checkAddressQuota(ctx, q, poolID); err != nil {
		return db.IpAddress{}, err
	}
	placed, err := q.AssignIPAddress(ctx, db.AssignIPAddressParams{
		WarmupStartedAt: api.PgTimestamp(in.WarmupStartedAt), ID: address.ID, PoolID: poolID,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.IpAddress{}, ErrPoolNotWritable
	}
	if err != nil {
		return db.IpAddress{}, fmt.Errorf("ippool: place address: %w", err)
	}
	return placed, nil
}

// ListAddresses returns one page of a pool's addresses in ID order, page.Limit rows, for
// api.Paginate. The cursor is the address ID.
func (s *Service) ListAddresses(ctx context.Context, poolID uuid.UUID, page api.Page) ([]db.IpAddress, error) {
	if _, err := s.GetPool(ctx, poolID); err != nil {
		return nil, err
	}
	params := db.ListIPAddressesByPoolParams{
		PoolID: pgtype.UUID{Bytes: poolID, Valid: true}, Limit: page.Limit(),
	}
	if page.HasCursor() {
		afterID, err := uuid.Parse(page.Cursor[0])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterID = true, afterID
	}
	rows, err := s.store.ListIPAddressesByPool(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("ippool: list addresses: %w", err)
	}
	return rows, nil
}

// ListUnassigned returns the addresses agents reported that no pool holds yet, which is the set an
// operator places in a pool. The contract has no operation for it.
func (s *Service) ListUnassigned(ctx context.Context) ([]db.IpAddress, error) {
	rows, err := s.store.ListUnassignedIPAddresses(ctx)
	if err != nil {
		return nil, fmt.Errorf("ippool: list unassigned addresses: %w", err)
	}
	return rows, nil
}

// GetAddress returns a pool's address. An address in another pool is not found.
func (s *Service) GetAddress(ctx context.Context, poolID, addressID uuid.UUID) (db.IpAddress, error) {
	address, err := s.store.GetIPAddressByPool(ctx, db.GetIPAddressByPoolParams{
		ID: addressID, PoolID: pgtype.UUID{Bytes: poolID, Valid: true},
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.IpAddress{}, ErrAddressNotFound
	}
	if err != nil {
		return db.IpAddress{}, fmt.Errorf("ippool: read address: %w", err)
	}
	return address, nil
}

// DeleteAddress removes an address that is not sending. An active address is refused, so the
// operator pauses it first and a pool that still needs it keeps it.
func (s *Service) DeleteAddress(ctx context.Context, poolID, addressID uuid.UUID) error {
	address, err := s.GetAddress(ctx, poolID, addressID)
	if err != nil {
		return err
	}
	if address.Status == addressStatusActive {
		return ErrAddressDeleteConflict
	}
	if _, err := s.store.DeleteIPAddress(ctx, addressID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrAddressDeleteConflict
		}
		return fmt.Errorf("ippool: delete address: %w", err)
	}
	return nil
}

// SetAddressStatus activates or pauses an address. Activation is gated on the facts an agent
// reports: the machine it is attached to, its PTR hostname, and a completed FCrDNS check.
func (s *Service) SetAddressStatus(ctx context.Context, poolID, addressID uuid.UUID, status string) (db.IpAddress, error) {
	address, err := s.GetAddress(ctx, poolID, addressID)
	if err != nil {
		return db.IpAddress{}, err
	}
	status, err = validateAddressStatus(status)
	if err != nil {
		return db.IpAddress{}, err
	}
	pool, err := s.GetPool(ctx, poolID)
	if err != nil {
		return db.IpAddress{}, err
	}
	if status == addressStatusActive {
		if pool.Status == poolStatusDraining {
			return db.IpAddress{}, ErrAddressStateConflict
		}
		if err := activationGate(address); err != nil {
			return db.IpAddress{}, err
		}
	}
	updated, err := s.store.UpdateIPAddressStatus(ctx, db.UpdateIPAddressStatusParams{
		Status: status, PauseReason: pauseReason(status), ID: addressID,
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows), constraintOn(err, constraintActiveIPPoolNeedsAddress):
		return db.IpAddress{}, ErrAddressStateConflict
	case constraintOn(err, constraintActiveAddressCheck):
		return db.IpAddress{}, ErrAddressActivationGate
	case err != nil:
		return db.IpAddress{}, fmt.Errorf("ippool: update address status: %w", err)
	}
	return updated, nil
}

// activationGate reports why an address cannot become active yet.
func activationGate(address db.IpAddress) error {
	if !address.AgentID.Valid || address.PtrHostname == nil || *address.PtrHostname == "" || !address.FcrdnsCheckedAt.Valid {
		return ErrAddressActivationGate
	}
	return nil
}

// pauseReason is the free-text reason a paused address carries; the schema requires one.
func pauseReason(status string) *string {
	if status != addressStatusPaused {
		return nil
	}
	reason := defaultPauseReason
	return &reason
}

// SetAddressReputation is the contract's reputation-score operation. The design removed the stored
// score: reputation is measured from delivery outcomes, so there is nothing to write.
func (s *Service) SetAddressReputation(ctx context.Context, poolID, addressID uuid.UUID) error {
	if _, err := s.GetAddress(ctx, poolID, addressID); err != nil {
		return err
	}
	return ErrReputationNotStored
}

// checkAddressQuota charges one address to every workspace that leases the pool, as the old
// platform did when it added an address to a dedicated pool.
func (s *Service) checkAddressQuota(ctx context.Context, q db.Querier, poolID uuid.UUID) error {
	leases, err := q.ListDedicatedIPLeasesByPool(ctx, poolID)
	if err != nil {
		return fmt.Errorf("ippool: read pool leases: %w", err)
	}
	for _, lease := range leases {
		if err := checkQuota(ctx, q, lease.TenantID, quotaAddresses, addressPlacementIncrement); err != nil {
			return err
		}
	}
	return nil
}

// quotaResource is the dedicated-IP limit a check charges.
type quotaResource int

const (
	quotaLeases quotaResource = iota + 1
	quotaAddresses
)

// checkQuota refuses a change that would take a workspace past its limit. A workspace with no limit
// profile has no limit.
func checkQuota(ctx context.Context, q db.Querier, tenantID uuid.UUID, resource quotaResource, increment int64) error {
	quotas, err := q.GetEffectiveTenantQuotas(ctx, tenantID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("ippool: read workspace limits: %w", err)
	}
	usage, err := q.GetTenantQuotaUsage(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("ippool: read workspace usage: %w", err)
	}
	limit, used := quotaLimitAndUsage(quotas, usage, resource)
	if limit == quotaUnlimited || used+increment <= int64(limit) {
		return nil
	}
	return ErrQuotaExceeded
}

func quotaLimitAndUsage(quotas db.GetEffectiveTenantQuotasRow, usage db.GetTenantQuotaUsageRow, resource quotaResource) (int32, int64) {
	switch resource {
	case quotaLeases:
		return quotas.MaxDedicatedIpLeases, usage.DedicatedIpLeases
	case quotaAddresses:
		return quotas.MaxDedicatedIpAddresses, usage.DedicatedIpAddresses
	default:
		return quotaUnlimited, 0
	}
}

// addressDate is the day part of a reported sent count, as the agent configuration carries it.
func addressDate(value pgtype.Date) string {
	if !value.Valid {
		return ""
	}
	return value.Time.Format(time.DateOnly)
}
