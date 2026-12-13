// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

type relayRows struct {
	relay db.SmtpRelay
	err   error
}

func (r relayRows) GetSMTPRelayByRef(_ context.Context, arg db.GetSMTPRelayByRefParams) (db.SmtpRelay, error) {
	relay := r.relay
	relay.TenantID, relay.RelayRef = arg.TenantID, arg.RelayRef
	return relay, r.err
}

type relayCredentials struct {
	paths []string
}

func (c *relayCredentials) GetSMTPRelay(_ context.Context, _ uuid.UUID, path string) (secrets.SMTPRelaySecret, error) {
	c.paths = append(c.paths, path)
	return secrets.SMTPRelaySecret{Host: "smtp.relay.example", Port: 587, Username: "user", Password: "pass"}, nil
}

func relayTask(tenantID uuid.UUID) *events.SmtpEgressTask {
	return &events.SmtpEgressTask{
		Metadata: &events.EgressMetadata{TenantId: tenantID.String()},
		DeliveryTarget: &events.SmtpDeliveryTarget{Target: &events.SmtpDeliveryTarget_SmarthostRelay{
			SmarthostRelay: &events.SmarthostRelayDelivery{RelayRef: "relay-primary"}}},
	}
}

func TestStoredSmarthostsReadTheRelayAndItsCredentials(t *testing.T) {
	active := true
	credentials := &relayCredentials{}
	stored := StoredSmarthosts{Queries: relayRows{relay: db.SmtpRelay{VaultPath: "relays/primary", IsActive: &active}}, Secrets: credentials}

	got, err := stored.Resolve(t.Context(), relayTask(uuid.New()), DeliverySource{})

	require.NoError(t, err)
	assert.Equal(t, Smarthost{Host: "smtp.relay.example", Port: 587, Username: "user", Password: "pass"}, got)
	assert.Equal(t, []string{"relays/primary"}, credentials.paths)
}

func TestStoredSmarthostsRefuseAnInactiveRelay(t *testing.T) {
	inactive := false
	credentials := &relayCredentials{}
	stored := StoredSmarthosts{Queries: relayRows{relay: db.SmtpRelay{IsActive: &inactive}}, Secrets: credentials}

	_, err := stored.Lookup(t.Context(), uuid.New(), "relay-primary")

	require.ErrorIs(t, err, ErrRelayInactive)
	assert.Empty(t, credentials.paths, "an inactive relay's credentials are not read")
}

func TestStoredSmarthostsReportAMissingRelay(t *testing.T) {
	stored := StoredSmarthosts{Queries: relayRows{err: errors.New("no rows")}, Secrets: &relayCredentials{}}
	_, err := stored.Lookup(t.Context(), uuid.New(), "relay-primary")
	require.Error(t, err)
}

type failingSmarthosts struct{ err error }

func (f failingSmarthosts) Resolve(context.Context, *events.SmtpEgressTask, DeliverySource) (Smarthost, error) {
	return Smarthost{}, f.err
}

func TestTransportDefersASmarthostItCannotResolveNow(t *testing.T) {
	task := relayTask(uuid.New())
	unavailable := NewRavenTransport(config.Delivery{}, failingSmarthosts{err: ErrSmarthostUnavailable})
	assert.Equal(t, DeliveryStatusDeferred, unavailable.Deliver(t.Context(), task, Message{}, DeliverySource{}).Status)

	refused := NewRavenTransport(config.Delivery{}, failingSmarthosts{err: ErrRelayInactive})
	assert.Equal(t, DeliveryStatusFailed, refused.Deliver(t.Context(), task, Message{}, DeliverySource{}).Status)

	unconfigured := NewRavenTransport(config.Delivery{}, nil)
	assert.Equal(t, DeliveryStatusFailed, unconfigured.Deliver(t.Context(), task, Message{}, DeliverySource{}).Status)
}
