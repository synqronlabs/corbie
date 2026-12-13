// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package ippool

import (
	"fmt"
	"net/netip"
	"strings"
	"time"

	"uuid"

	"corbie.sh/controlplane/api"
)

// Pool stream types and statuses (core/docs/design/delivery.md, "Pools and queues").
const (
	streamTypeTransactional = "transactional"
	streamTypeMarketing     = "marketing"
	streamTypeSystem        = "system"
	streamTypeRelay         = "relay"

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

// The pool bounds the contract states.
const (
	maxPoolName       = 100
	defaultPoolWeight = 100
	maxPoolWeight     = 10000
)

// PoolInput is a pool to create or reconcile.
type PoolInput struct {
	Name       string
	StreamType string
	// Status is required by reconcile and ignored by create, which always starts provisioning.
	Status string
	// Weight is required by reconcile; create defaults it.
	Weight *int32
	// WarmupSteps is the pool's ramp; none means its addresses send without a cap.
	WarmupSteps []WarmupStep
}

// AddressInput is an address to place in a pool. WarmupStartedAt dates an already warm address's
// warmup earlier; without it, the warmup starts when the address first becomes active.
type AddressInput struct {
	Address         string
	WarmupStartedAt *time.Time
}

// LeaseInput is a dedicated lease to create.
type LeaseInput struct {
	TenantSlug string
	PoolID     uuid.UUID
	Ref        string
}

// validatePool normalizes and checks a pool. reconcile requires the status and weight.
func validatePool(in PoolInput, reconcile bool) (PoolInput, error) {
	name := strings.TrimSpace(in.Name)
	switch {
	case name == "":
		return PoolInput{}, invalidField("name", "name is required")
	case len(name) > maxPoolName:
		return PoolInput{}, invalidField("name", "name must be 100 characters or fewer")
	}
	streamType := strings.TrimSpace(in.StreamType)
	if !validStreamType(streamType) {
		return PoolInput{}, invalidField("stream_type", "stream_type must be 'transactional', 'marketing', 'system', or 'relay'")
	}
	status := strings.TrimSpace(in.Status)
	if reconcile || status != "" {
		if !validPoolStatus(status) {
			return PoolInput{}, invalidField("status", "status must be 'provisioning', 'active', 'paused', or 'draining'")
		}
	}
	weight, err := poolWeight(in.Weight, reconcile)
	if err != nil {
		return PoolInput{}, err
	}
	if err := validateWarmupSteps(streamType, in.WarmupSteps); err != nil {
		return PoolInput{}, err
	}
	return PoolInput{Name: name, StreamType: streamType, Status: status, Weight: &weight, WarmupSteps: in.WarmupSteps}, nil
}

// poolWeight checks a pool's weight, defaulting it on create.
func poolWeight(weight *int32, required bool) (int32, error) {
	switch {
	case weight == nil && required:
		return 0, invalidField("weight", "weight is required")
	case weight == nil:
		return defaultPoolWeight, nil
	case *weight < 1 || *weight > maxPoolWeight:
		return 0, invalidField("weight", fmt.Sprintf("weight must be between 1 and %d", maxPoolWeight))
	}
	return *weight, nil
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

// validateAddress normalizes an address and checks its warmup start, which may not be in the future.
func validateAddress(in AddressInput, now time.Time) (netip.Addr, error) {
	address, err := netip.ParseAddr(strings.TrimSpace(in.Address))
	if err != nil {
		return netip.Addr{}, invalidField("ip_address", "ip_address must be a valid IP address")
	}
	if in.WarmupStartedAt != nil && in.WarmupStartedAt.After(now) {
		return netip.Addr{}, invalidField("warmup_started_at", "warmup_started_at cannot be in the future")
	}
	return address, nil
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
