package ippool

import (
	"math"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"

	"corbie.sh/controlplane/api"
)

// Pool stream types and statuses. The contract exposes the three listener stream types; the schema
// and core/docs/design/delivery.md also allow a relay pool, which the contract does not yet offer.
const (
	streamTypeTransactional = "transactional"
	streamTypeMarketing     = "marketing"
	streamTypeSystem        = "system"
	streamTypeRelay         = "relay"

	poolTypeShared    = "shared"
	poolTypeDedicated = "dedicated"

	poolStatusProvisioning = "provisioning"
	poolStatusActive       = "active"
	poolStatusPaused       = "paused"
	poolStatusDraining     = "draining"

	addressStatusProvisioning = "provisioning"
	addressStatusActive       = "active"
	addressStatusPaused       = "paused"

	agentStatusEnrolling = "enrolling"
	agentStatusActive    = "active"
	agentStatusRevoked   = "revoked"
)

// The bounds and defaults the old platform API enforced.
const (
	maxPoolName        = 100
	defaultPoolWeight  = 100
	minWarmupRate      = 0.001
	maxWarmupRate      = 999999999.999
	defaultWarmupStart = 100.0
	defaultWarmupMax   = 10000.0
)

// PoolInput is a pool to create or reconcile. PoolType is accepted because the contract still
// carries it, but a pool is dedicated when it has a lease, so it is not stored.
type PoolInput struct {
	Name       string
	PoolType   string
	StreamType string
	// Status is required by reconcile and ignored by create, which always starts provisioning.
	Status string
}

// AddressInput is an address to place in a pool. The warmup rate fields are the removed per-IP
// parameters the contract still carries: they are validated so callers get the old answers, but an
// address's warmup now comes from its schedule.
type AddressInput struct {
	Address            string
	WarmupStartedAt    *time.Time
	WarmupStartRateDay *float64
	WarmupMaxRateDay   *float64
	WarmupDurationSecs *int64
	MaxConcurrency     *int32
}

// LeaseInput is a dedicated lease to create.
type LeaseInput struct {
	TenantSlug string
	PoolID     uuid.UUID
	Ref        string
}

// validatePool normalizes and checks a pool. requireStatus is set by reconcile.
func validatePool(in PoolInput, requireStatus bool) (PoolInput, error) {
	name := strings.TrimSpace(in.Name)
	switch {
	case name == "":
		return PoolInput{}, invalidField("name", "name is required")
	case len(name) > maxPoolName:
		return PoolInput{}, invalidField("name", "name must be 100 characters or fewer")
	}
	poolType := strings.TrimSpace(in.PoolType)
	if poolType != poolTypeShared && poolType != poolTypeDedicated {
		return PoolInput{}, invalidField("pool_type", "pool_type must be 'shared' or 'dedicated'")
	}
	streamType := strings.TrimSpace(in.StreamType)
	if !validStreamType(streamType) {
		return PoolInput{}, invalidField("stream_type", "stream_type must be 'transactional', 'marketing', or 'system'")
	}
	status := strings.TrimSpace(in.Status)
	if requireStatus || status != "" {
		if !validPoolStatus(status) {
			return PoolInput{}, invalidField("status", "status must be 'provisioning', 'active', 'paused', or 'draining'")
		}
	}
	return PoolInput{Name: name, PoolType: poolType, StreamType: streamType, Status: status}, nil
}

func validStreamType(value string) bool {
	switch value {
	case streamTypeTransactional, streamTypeMarketing, streamTypeSystem, streamTypeRelay:
		return true
	default:
		return false
	}
}

// validPoolStatus reports whether a pool can be stored in the status. There is no retired state:
// deleting a drained pool removes it (core/docs/design/delivery.md, "Pools and queues").
func validPoolStatus(value string) bool {
	switch value {
	case poolStatusProvisioning, poolStatusActive, poolStatusPaused, poolStatusDraining:
		return true
	default:
		return false
	}
}

// validateAddress normalizes an address and checks the warmup parameters the contract still sends.
func validateAddress(in AddressInput) (netip.Addr, error) {
	address, err := netip.ParseAddr(strings.TrimSpace(in.Address))
	if err != nil {
		return netip.Addr{}, invalidField("ip_address", "ip_address must be a valid IP address")
	}
	if err := validateWarmupRates(in.WarmupStartRateDay, in.WarmupMaxRateDay); err != nil {
		return netip.Addr{}, err
	}
	if in.WarmupDurationSecs != nil && *in.WarmupDurationSecs < 0 {
		return netip.Addr{}, invalidField("warmup_duration_seconds", "warmup_duration_seconds must be non-negative")
	}
	if in.MaxConcurrency != nil && *in.MaxConcurrency <= 0 {
		return netip.Addr{}, invalidField("max_concurrency", "max_concurrency must be positive")
	}
	return address, nil
}

// validateWarmupRates applies the old per-IP rate rules, including the defaults that bounded the
// maximum against the start rate when only one was sent.
func validateWarmupRates(start, ceiling *float64) error {
	if start != nil && !validWarmupRate(*start) {
		return invalidField("warmup_start_rate_per_day", "warmup_start_rate_per_day must be between 0.001 and 999999999.999")
	}
	if ceiling != nil && !validWarmupRate(*ceiling) {
		return invalidField("warmup_max_rate_per_day", "warmup_max_rate_per_day must be between 0.001 and 999999999.999")
	}
	startRate, maxRate := defaultWarmupStart, defaultWarmupMax
	if start != nil {
		startRate = *start
	}
	if ceiling != nil {
		maxRate = *ceiling
	}
	if maxRate < startRate {
		return invalidField("warmup_max_rate_per_day", "warmup_max_rate_per_day must be greater than or equal to warmup_start_rate_per_day")
	}
	return nil
}

func validWarmupRate(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= minWarmupRate && value <= maxWarmupRate
}

// validateAddressStatus checks the two statuses an operator may set.
func validateAddressStatus(status string) (string, error) {
	status = strings.TrimSpace(status)
	switch status {
	case addressStatusActive, addressStatusPaused:
		return status, nil
	default:
		return "", invalidField("status", "status must be 'active' or 'paused'")
	}
}

// invalidField is a validation failure with the contract's problem pointer.
func invalidField(field, detail string) error {
	return api.Invalid(detail, api.FieldError{Pointer: "/" + field, Code: "invalid", Detail: detail})
}
