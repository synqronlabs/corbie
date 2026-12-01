package ippool

import (
	"errors"
	"net/http"

	"corbie.sh/controlplane/api"
)

// The IP inventory resource's domain errors. The problem codes are the ones the platform API
// already answered with, except where core/docs/design/delivery.md removed the state a code
// described.
var (
	// ErrPoolNotFound is a pool the platform does not have.
	ErrPoolNotFound = errors.New("ippool: pool not found")
	// ErrAddressNotFound is an address the platform does not have, or one no agent has reported.
	ErrAddressNotFound = errors.New("ippool: address not found")
	// ErrAddressConflict is an address already placed in another pool.
	ErrAddressConflict = errors.New("ippool: address is in another pool")
	// ErrLeaseNotFound is a dedicated lease the workspace does not have.
	ErrLeaseNotFound = errors.New("ippool: dedicated lease not found")
	// ErrLeaseTargetNotFound is a lease request whose workspace or pool does not exist.
	ErrLeaseTargetNotFound = errors.New("ippool: lease workspace or pool not found")
	// ErrPoolNameTaken is a pool name another pool already has.
	ErrPoolNameTaken = errors.New("ippool: pool name already exists")
	// ErrPoolTransition is a lifecycle change the pool's state does not allow.
	ErrPoolTransition = errors.New("ippool: invalid pool transition")
	// ErrPoolDeleteConflict is a pool that is not drained, empty, and unleased.
	ErrPoolDeleteConflict = errors.New("ippool: pool is not drained and empty")
	// ErrPoolNotWritable is an address change to a pool that is draining.
	ErrPoolNotWritable = errors.New("ippool: pool is draining")
	// ErrAddressStateConflict is an address status change its pool does not allow.
	ErrAddressStateConflict = errors.New("ippool: address status conflicts with its pool")
	// ErrAddressActivationGate is an activation of an address with no agent, PTR, or FCrDNS check.
	ErrAddressActivationGate = errors.New("ippool: address has no agent, PTR hostname, or FCrDNS check")
	// ErrAddressDeleteConflict is a deletion of an address that is still sending.
	ErrAddressDeleteConflict = errors.New("ippool: address is still sending")
	// ErrLeasePoolNotProvisioning is a lease of a pool that is no longer provisioning.
	ErrLeasePoolNotProvisioning = errors.New("ippool: pool is not provisioning")
	// ErrLeasePoolAssigned is a lease of a pool another workspace already leases.
	ErrLeasePoolAssigned = errors.New("ippool: pool is already leased")
	// ErrLeaseRefTaken is a lease reference the workspace already uses.
	ErrLeaseRefTaken = errors.New("ippool: lease reference is already used")
	// ErrLeaseDeleteConflict is a lease that cannot end before its pool is drained.
	ErrLeaseDeleteConflict = errors.New("ippool: lease cannot be deleted yet")
	// ErrQuotaExceeded is a dedicated IP lease or address past the workspace's limit.
	ErrQuotaExceeded = errors.New("ippool: dedicated IP quota reached")
	// ErrReputationNotStored is the reputation-score operation, which the design removed: an IP's
	// reputation is measured from delivery outcomes, never stored.
	ErrReputationNotStored = errors.New("ippool: reputation is measured, not stored")
	// ErrWarmupScheduleUnavailable is a configuration entry for an address with a warmup schedule
	// when no schedule reader is wired.
	ErrWarmupScheduleUnavailable = errors.New("ippool: warmup schedules are not configured")

	// ErrEnrollmentInvalid is an enrollment token that is unknown, expired, or already used.
	ErrEnrollmentInvalid = errors.New("ippool: enrollment token is not valid")
	// ErrAgentNotFound is an edge agent the platform does not have.
	ErrAgentNotFound = errors.New("ippool: edge agent not found")
	// ErrAgentStateConflict is an edge-agent change its status does not allow.
	ErrAgentStateConflict = errors.New("ippool: edge agent is in another state")
	// ErrAgentNameTaken is an agent name another agent already has.
	ErrAgentNameTaken = errors.New("ippool: edge agent name already exists")
	// ErrAddressClaimed is a report for an address another agent already holds.
	ErrAddressClaimed = errors.New("ippool: address belongs to another agent")
)

// Errors is the resource's table in the one error mapping.
var Errors = []api.Mapping{
	{Err: ErrPoolNotFound, Status: http.StatusNotFound, Code: "ip_pool_not_found", Detail: "IP pool not found"},
	{Err: ErrAddressNotFound, Status: http.StatusNotFound, Code: "ip_address_not_found", Detail: "IP address not found"},
	{Err: ErrAddressConflict, Status: http.StatusConflict, Code: "ip_address_conflict", Detail: "IP address already exists in another pool"},
	{Err: ErrLeaseNotFound, Status: http.StatusNotFound, Code: "dedicated_ip_lease_not_found", Detail: "dedicated IP lease not found"},
	{Err: ErrLeaseTargetNotFound, Status: http.StatusNotFound, Code: "tenant_or_pool_not_found", Detail: "workspace or IP pool not found"},
	{Err: ErrPoolNameTaken, Status: http.StatusConflict, Code: "ip_pool_conflict", Detail: "IP pool name already exists"},
	{Err: ErrPoolTransition, Status: http.StatusConflict, Code: "ip_pool_transition_invalid", Detail: "invalid IP pool lifecycle transition or active pool has no active IP addresses"},
	{Err: ErrPoolDeleteConflict, Status: http.StatusConflict, Code: "ip_pool_delete_conflict", Detail: "IP pool must be drained, empty, and unleased before deletion"},
	{Err: ErrPoolNotWritable, Status: http.StatusConflict, Code: "ip_pool_state_conflict", Detail: "cannot change the IP addresses of a draining pool"},
	{Err: ErrAddressStateConflict, Status: http.StatusConflict, Code: "ip_address_status_conflict", Detail: "IP address cannot change status in the pool's current state"},
	{Err: ErrAddressActivationGate, Status: http.StatusConflict, Code: "ip_address_status_conflict", Detail: "an IP address becomes active only after its agent, PTR hostname, and FCrDNS check are recorded"},
	{Err: ErrAddressDeleteConflict, Status: http.StatusConflict, Code: "ip_address_delete_conflict", Detail: "IP address must be paused before deletion"},
	{Err: ErrLeasePoolNotProvisioning, Status: http.StatusConflict, Code: "pool_state_conflict", Detail: "dedicated IP leases can only be created while the pool is provisioning"},
	{Err: ErrLeasePoolAssigned, Status: http.StatusConflict, Code: "dedicated_ip_lease_conflict", Detail: "dedicated IP pool is already assigned"},
	{Err: ErrLeaseRefTaken, Status: http.StatusConflict, Code: "dedicated_ip_lease_ref_conflict", Detail: "the workspace already uses this lease reference"},
	{Err: ErrLeaseDeleteConflict, Status: http.StatusConflict, Code: "dedicated_ip_lease_delete_conflict", Detail: "dedicated IP lease can only be deleted after the pool is drained"},
	{Err: ErrQuotaExceeded, Status: http.StatusTooManyRequests, Code: "dedicated_ip_quota_exceeded", Detail: "the dedicated IP quota has been reached"},
	{Err: ErrReputationNotStored, Status: http.StatusUnprocessableEntity, Code: "reputation_not_stored", Detail: "reputation is measured from delivery outcomes and is not stored per address"},
	{Err: ErrEnrollmentInvalid, Status: http.StatusNotFound, Code: "enrollment_invalid", Detail: "the enrollment token is unknown, expired, or already used"},
	{Err: ErrAgentNotFound, Status: http.StatusNotFound, Code: "edge_agent_not_found", Detail: "edge agent not found"},
	{Err: ErrAgentStateConflict, Status: http.StatusConflict, Code: "edge_agent_state_conflict", Detail: "the edge agent is in another state"},
	{Err: ErrAgentNameTaken, Status: http.StatusConflict, Code: "edge_agent_conflict", Detail: "edge agent name already exists"},
	{Err: ErrAddressClaimed, Status: http.StatusConflict, Code: "ip_address_claimed", Detail: "the address belongs to another agent"},
}
