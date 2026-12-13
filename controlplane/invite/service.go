// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package invite is the control plane's invite resource: joining a workspace by explicit invite
// only (docs/design/identity.md, "Membership"). An invite's token is minted by the system mail
// sender when it sends the invite and is kept only as a hash on the mail job, so the invite row holds
// none; accepting consumes it once.
package invite

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	"corbie.sh/mail/mailaddr"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/systemmail"
)

// The invite's mail job.
const (
	// MailKind is the system mail kind the sender renders an invite with.
	MailKind = string(systemmail.KindWorkspaceInvite)
	// ResourceType names an invite on its mail job.
	ResourceType = "workspace_invite"
	// mailAttempts is how often the sender tries the invite mail, as the scheduler's notices do.
	mailAttempts = 10
)

// Lifetime is how long an invite may be accepted.
const Lifetime = 7 * 24 * time.Hour

// Store is what the invite operations read outside a transaction. *db.Queries implements it.
type Store interface {
	ListInvitesPage(ctx context.Context, arg db.ListInvitesPageParams) ([]db.WorkspaceInvite, error)
}

// Service holds the invite operations.
type Service struct {
	store Store
	tx    api.TxRunner
	now   func() time.Time
}

// Options are what a Service is built from. Store and Tx are required.
type Options struct {
	Store Store
	Tx    api.TxRunner
	Now   func() time.Time
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("invite: store and transactions are required")
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Service{store: opts.Store, tx: opts.Tx, now: now}, nil
}

// Create invites an email address with a role and queues the invite mail in the same transaction.
// Only an owner invites an owner.
func (s *Service) Create(ctx context.Context, t tenant.Tenant, inviter identity.Principal, email string, role identity.Role) (db.WorkspaceInvite, error) {
	address, err := normalizeEmail(email)
	if err != nil {
		return db.WorkspaceInvite{}, err
	}
	if !role.Valid() {
		return db.WorkspaceInvite{}, api.Invalidf("role must be owner, admin, or operator")
	}
	if role == identity.RoleOwner && !isOwner(inviter) {
		return db.WorkspaceInvite{}, ErrOwnerOnly
	}
	var created db.WorkspaceInvite
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		params := db.CreateInviteParams{TenantID: t.ID, Role: string(role), Email: address, ExpiresAt: s.now().Add(Lifetime).UTC()}
		if inviter.Kind == identity.Human {
			params.InvitedBy = &inviter.UserID
		}
		if created, err = q.CreateInvite(ctx, params); err != nil {
			return fmt.Errorf("invite: create: %w", err)
		}
		if err := queueMail(ctx, q, t, created); err != nil {
			return err
		}
		actorID, actorKind := identity.AuditActor(inviter)
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &t.ID, ActorID: actorID, ActorKind: actorKind,
			Action: "invite.create", ResourceType: "workspace_invite", ResourceID: created.ID.String(), Status: "success",
			Details: map[string]any{"role": string(role), "email": address},
		})
	})
	return created, err
}

// queueMail queues the invite's mail; the sender mints its token when it sends it.
func queueMail(ctx context.Context, q db.Querier, t tenant.Tenant, inv db.WorkspaceInvite) error {
	payload, err := json.Marshal(systemmail.InvitePayload{
		InviteID:      inv.ID,
		WorkspaceSlug: t.Slug,
		Role:          inv.Role,
		ExpiresAt:     inv.ExpiresAt.UTC(),
	})
	if err != nil {
		return fmt.Errorf("invite: encode mail: %w", err)
	}
	resourceType, resourceID, slug := ResourceType, inv.ID.String(), t.Slug
	if _, err := q.EnqueueSystemMailJob(ctx, db.EnqueueSystemMailJobParams{
		Kind: MailKind, DedupeKey: ResourceType + ":" + resourceID, TenantID: &t.ID,
		TenantSlug: &slug, Recipient: inv.Email, Payload: payload, ResourceType: &resourceType, ResourceID: &resourceID,
		MaxAttempts: mailAttempts,
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("invite: queue mail: %w", err)
	}
	return nil
}

// List returns one page of the workspace's invites, newest first: page.Limit rows, for
// api.Paginate; the cursor is the creation time and the ID.
func (s *Service) List(ctx context.Context, t tenant.Tenant, page api.Page) ([]db.WorkspaceInvite, error) {
	params := db.ListInvitesPageParams{TenantID: t.ID, RowLimit: page.Limit()}
	if page.HasCursor() {
		created, err := time.Parse(time.RFC3339Nano, page.Cursor[0])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		after, err := uuid.Parse(page.Cursor[1])
		if err != nil {
			return nil, api.ErrInvalidPageToken
		}
		params.HasCursor, params.AfterCreatedAt, params.AfterID = true, pgtype.Timestamptz{Time: created, Valid: true}, after
	}
	rows, err := s.store.ListInvitesPage(ctx, params)
	if err != nil {
		return nil, fmt.Errorf("invite: list: %w", err)
	}
	return rows, nil
}

// Cursor is an invite's place in the list.
func Cursor(inv db.WorkspaceInvite) []string {
	return []string{inv.CreatedAt.UTC().Format(time.RFC3339Nano), inv.ID.String()}
}

// Revoke revokes a pending invite, cancels its mail if it has not been sent, and makes a link
// already sent useless.
func (s *Service) Revoke(ctx context.Context, t tenant.Tenant, actor identity.Principal, id uuid.UUID) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		n, err := q.RevokeInvite(ctx, db.RevokeInviteParams{TenantID: t.ID, ID: id})
		if err != nil {
			return fmt.Errorf("invite: revoke: %w", err)
		}
		if n == 0 {
			return ErrNotFound
		}
		resourceType, resourceID := ResourceType, id.String()
		resource := db.CancelPendingSystemMailJobsByResourceParams{ResourceType: &resourceType, ResourceID: &resourceID}
		if err := q.CancelPendingSystemMailJobsByResource(ctx, resource); err != nil {
			return fmt.Errorf("invite: cancel mail: %w", err)
		}
		if err := q.ClearSystemMailJobTokensByResource(ctx, db.ClearSystemMailJobTokensByResourceParams(resource)); err != nil {
			return fmt.Errorf("invite: clear token: %w", err)
		}
		actorID, actorKind := identity.AuditActor(actor)
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &t.ID, ActorID: actorID, ActorKind: actorKind,
			Action: "invite.revoke", ResourceType: "workspace_invite", ResourceID: id.String(), Status: "success",
		})
	})
}

// normalizeEmail checks that an address is a bare mailbox and lowercases its domain.
func normalizeEmail(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	parsed, err := mailaddr.ParseMailbox(raw)
	if err != nil || !strings.EqualFold(parsed.String(), raw) {
		return "", api.Invalid("email must be a valid email address",
			api.FieldError{Pointer: "/email", Code: "invalid", Detail: "email must be a valid email address"})
	}
	parsed.Domain = strings.ToLower(parsed.Domain)
	return parsed.String(), nil
}

// isOwner reports whether the principal is a person with the owner role in the workspace.
func isOwner(p identity.Principal) bool {
	return p.Kind == identity.Human && p.Role == identity.RoleOwner
}
