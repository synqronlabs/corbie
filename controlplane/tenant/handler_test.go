// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package tenant_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/controlplane/tenant"
	db "corbie.sh/store/postgres/gen"
)

// fakeStore is a tenant.Store over fixed workspaces and holds.
type fakeStore struct {
	tenants map[string]db.Tenant
	holds   map[uuid.UUID]db.GetTenantHoldsRow
}

func (f fakeStore) GetTenantBySlug(_ context.Context, slug string) (db.Tenant, error) {
	row, ok := f.tenants[slug]
	if !ok {
		return db.Tenant{}, pgx.ErrNoRows
	}
	return row, nil
}

func (f fakeStore) ListTenantsPage(context.Context, db.ListTenantsPageParams) ([]db.ListTenantsPageRow, error) {
	return nil, nil
}

func (f fakeStore) CreateTenant(context.Context, string) (db.Tenant, error) {
	return db.Tenant{}, errors.New("not used")
}

func (f fakeStore) GetTenantHolds(_ context.Context, id uuid.UUID) (db.GetTenantHoldsRow, error) {
	return f.holds[id], nil
}

func (f fakeStore) ListTenantHolds(context.Context, uuid.UUID) ([]db.TenantHold, error) {
	return nil, nil
}

// noTx and noBucket refuse: the handler tests change no workspace.
type noTx struct{}

func (noTx) RunInTx(context.Context, func(db.Querier) error) error { return errors.New("not used") }

type noBucket struct{}

func (noBucket) Put(context.Context, string, []byte) (uint64, error) {
	return 0, errors.New("not used")
}

func (noBucket) Delete(context.Context, string, ...jetstream.KVDeleteOpt) error {
	return errors.New("not used")
}

func newHandler(t *testing.T, store tenant.Store) *tenant.Handler {
	t.Helper()
	errs, err := api.NewErrors(slog.New(slog.DiscardHandler), tenant.Errors)
	require.NoError(t, err)
	svc, err := tenant.NewService(tenant.Options{
		Store: store, Tx: noTx{}, Bucket: noBucket{}, Logger: slog.New(slog.DiscardHandler),
	})
	require.NoError(t, err)
	return tenant.NewHandler(svc, errs)
}

func TestGetPlatformTenantReturnsTheWorkspaceAndItsHolds(t *testing.T) {
	id := uuid.New()
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	closed := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	handler := newHandler(t, fakeStore{
		tenants: map[string]db.Tenant{"acme": {
			ID: id, Slug: "acme", Status: "closing",
			CreatedAt: pgtype.Timestamptz{Time: created, Valid: true},
			ClosingAt: pgtype.Timestamptz{Time: closed, Valid: true},
		}},
		holds: map[uuid.UUID]db.GetTenantHoldsRow{id: {Access: true}},
	})

	res, err := handler.GetPlatformTenant(context.Background(), gen.GetPlatformTenantParams{Slug: "acme"})
	require.NoError(t, err)
	out, ok := res.(*gen.TenantHeaders)
	require.True(t, ok)
	assert.Equal(t, id, out.Response.ID)
	assert.Equal(t, gen.TenantSlug("acme"), out.Response.Slug)
	assert.Equal(t, gen.TenantStatusClosed, out.Response.Status)
	assert.Equal(t, created, out.Response.CreatedAt)
	closedAt, ok := out.Response.ClosedAt.Get()
	require.True(t, ok)
	assert.Equal(t, closed, closedAt)
	assert.True(t, out.Response.Held.Access)
	assert.False(t, out.Response.Held.Outbound)
}

func TestGetPlatformTenantUnknownSlugIsNotFound(t *testing.T) {
	handler := newHandler(t, fakeStore{tenants: map[string]db.Tenant{}})
	res, err := handler.GetPlatformTenant(context.Background(), gen.GetPlatformTenantParams{Slug: "missing"})
	require.NoError(t, err)
	notFound, ok := res.(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "tenant_not_found", notFound.Response.Code)
}
