// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package member_test

import (
	"context"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/member"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil"
)

type fixture struct {
	svc       *member.Service
	q         *db.Queries
	pool      *pgxpool.Pool
	workspace tenant.Tenant
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	pool := testutil.NewPostgresPool(t)
	tx, err := api.NewTxRunner(pool)
	require.NoError(t, err)
	q := db.New(pool)
	svc, err := member.NewService(member.Options{Store: q, Tx: tx})
	require.NoError(t, err)
	row, err := q.CreateTenant(context.Background(), "acme")
	require.NoError(t, err)
	return fixture{svc: svc, q: q, pool: pool, workspace: tenant.Tenant{ID: row.ID, Slug: row.Slug, State: tenant.Active}}
}

// join adds a user with the role and returns the principal they act as.
func (f fixture) join(t *testing.T, role identity.Role) identity.Principal {
	t.Helper()
	ctx := context.Background()
	user, err := f.q.CreateUser(ctx, db.CreateUserParams{DisplayName: string(role)})
	require.NoError(t, err)
	_, err = f.q.CreateMember(ctx, db.CreateMemberParams{TenantID: f.workspace.ID, UserID: user.ID, Role: string(role)})
	require.NoError(t, err)
	return identity.Principal{Kind: identity.Human, UserID: user.ID, TenantID: f.workspace.ID, Role: role}
}

func TestIntegrationOnlyOwnersChangeOwners(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	owner, admin, operator := f.join(t, identity.RoleOwner), f.join(t, identity.RoleAdmin), f.join(t, identity.RoleOperator)

	_, err := f.svc.ReplaceRole(ctx, f.workspace, admin, owner.UserID, identity.RoleAdmin)
	require.ErrorIs(t, err, member.ErrOwnerOnly, "an admin cannot demote an owner")
	_, err = f.svc.ReplaceRole(ctx, f.workspace, admin, operator.UserID, identity.RoleOwner)
	require.ErrorIs(t, err, member.ErrOwnerOnly, "an admin cannot make an owner")
	require.ErrorIs(t, f.svc.Remove(ctx, f.workspace, admin, owner.UserID), member.ErrOwnerOnly)
	machine := identity.Principal{Kind: identity.Machine, TenantID: f.workspace.ID, Role: identity.RoleOwner}
	require.ErrorIs(t, f.svc.Remove(ctx, f.workspace, machine, owner.UserID), member.ErrOwnerOnly, "a token is never an owner")

	updated, err := f.svc.ReplaceRole(ctx, f.workspace, admin, operator.UserID, identity.RoleAdmin)
	require.NoError(t, err, "an admin changes members who are not owners")
	assert.Equal(t, identity.RoleAdmin, updated.Role)
	require.NoError(t, f.svc.Remove(ctx, f.workspace, admin, operator.UserID))
	require.ErrorIs(t, f.svc.Remove(ctx, f.workspace, admin, operator.UserID), member.ErrNotFound)

	_, err = f.svc.ReplaceRole(ctx, f.workspace, owner, owner.UserID, identity.RoleAdmin)
	require.ErrorIs(t, err, member.ErrLastOwner, "the last owner keeps the role")
	require.ErrorIs(t, f.svc.Remove(ctx, f.workspace, owner, owner.UserID), member.ErrLastOwner)
	_, err = f.svc.ReplaceRole(ctx, f.workspace, owner, admin.UserID, identity.Role("auditor"))
	var invalid *api.ValidationError
	require.ErrorAs(t, err, &invalid)

	page, err := api.ParsePage(10, "", "members", 2, false)
	require.NoError(t, err)
	members, err := f.svc.List(ctx, f.workspace, page)
	require.NoError(t, err)
	assert.Len(t, members, 2)

	var roleChanges, removals int
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'member.role'`).Scan(&roleChanges))
	require.NoError(t, f.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action = 'member.remove'`).Scan(&removals))
	assert.Equal(t, 1, roleChanges)
	assert.Equal(t, 1, removals)
}

// TestIntegrationConcurrentOwnerRemovalsKeepAnOwner is the concurrent test the design asks for: two
// owners remove each other at once, and exactly one removal succeeds.
func TestIntegrationConcurrentOwnerRemovalsKeepAnOwner(t *testing.T) {
	for range 10 {
		f := newFixture(t)
		ctx := context.Background()
		a, b := f.join(t, identity.RoleOwner), f.join(t, identity.RoleOwner)

		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, pair := range [][2]identity.Principal{{a, b}, {b, a}} {
			wg.Go(func() { errs[i] = f.svc.Remove(ctx, f.workspace, pair[0], pair[1].UserID) })
		}
		wg.Wait()

		failed := 0
		for _, err := range errs {
			if err != nil {
				require.ErrorIs(t, err, member.ErrLastOwner)
				failed++
			}
		}
		assert.Equal(t, 1, failed, "exactly one removal fails")
		owners, err := f.q.CountOwners(ctx, f.workspace.ID)
		require.NoError(t, err)
		assert.Equal(t, int64(1), owners)
	}
}
