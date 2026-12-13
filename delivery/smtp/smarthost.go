// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"context"
	"errors"
	"fmt"

	"uuid"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// A relay task names its smarthost by a workspace relay reference. Where its server and
// credentials come from depends on who sends it: an edge agent fetches them from the control plane
// for one delivery (core/docs/design/delivery.md, "Smarthost relays"), and the control plane reads
// them from Postgres and OpenBao.

// ErrSmarthostUnavailable marks a smarthost that could not be resolved now but may be later, such
// as a fetch that timed out. The transport defers the task; any other resolution error fails it.
var ErrSmarthostUnavailable = errors.New("smtp: smarthost unavailable")

// Smarthost is a workspace relay's server and credentials, for one delivery.
type Smarthost struct {
	Host     string
	Port     int
	Username string
	Password string
}

// SmarthostResolver resolves a relay task's smarthost for one delivery from source.
type SmarthostResolver interface {
	Resolve(ctx context.Context, task *events.SmtpEgressTask, source DeliverySource) (Smarthost, error)
}

// RelayQuerier reads a workspace's relay. *db.Queries implements it.
type RelayQuerier interface {
	GetSMTPRelayByRef(ctx context.Context, arg db.GetSMTPRelayByRefParams) (db.SmtpRelay, error)
}

// RelaySecretStore reads a relay's credentials. *secrets.VaultTenantResourceSecretStore implements it.
type RelaySecretStore interface {
	GetSMTPRelay(ctx context.Context, tenantID uuid.UUID, relayRef string) (secrets.SMTPRelaySecret, error)
}

// StoredSmarthosts resolves smarthosts from the relay rows and their stored credentials.
type StoredSmarthosts struct {
	Queries RelayQuerier
	Secrets RelaySecretStore
}

// ErrRelayInactive is returned for a relay its workspace has turned off.
var ErrRelayInactive = errors.New("smtp: smarthost relay is inactive")

// Resolve resolves the task's relay.
func (s StoredSmarthosts) Resolve(ctx context.Context, task *events.SmtpEgressTask, _ DeliverySource) (Smarthost, error) {
	tenantID, err := uuid.Parse(task.GetMetadata().GetTenantId())
	if err != nil {
		return Smarthost{}, fmt.Errorf("parse relay task tenant id: %w", err)
	}
	return s.Lookup(ctx, tenantID, task.GetDeliveryTarget().GetSmarthostRelay().GetRelayRef())
}

// Lookup resolves a workspace's relay by its reference. A relay the workspace turned off is
// ErrRelayInactive.
func (s StoredSmarthosts) Lookup(ctx context.Context, tenantID uuid.UUID, relayRef string) (Smarthost, error) {
	if s.Queries == nil || s.Secrets == nil {
		return Smarthost{}, errors.New("smtp: smarthost store is not configured")
	}
	relay, err := s.Queries.GetSMTPRelayByRef(ctx, db.GetSMTPRelayByRefParams{TenantID: tenantID, RelayRef: relayRef})
	if err != nil {
		return Smarthost{}, fmt.Errorf("look up relay %q: %w", relayRef, err)
	}
	if relay.IsActive != nil && !*relay.IsActive {
		return Smarthost{}, ErrRelayInactive
	}
	secret, err := s.Secrets.GetSMTPRelay(ctx, tenantID, relay.VaultPath)
	if err != nil {
		return Smarthost{}, fmt.Errorf("read relay %q credentials: %w", relayRef, err)
	}
	return Smarthost{Host: secret.Host, Port: secret.Port, Username: secret.Username, Password: secret.Password}, nil
}
