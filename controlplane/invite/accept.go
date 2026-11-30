package invite

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
)

// Outcome is what an acceptance did.
type Outcome int

const (
	// Joined made the person a member.
	Joined Outcome = iota + 1
	// Awaiting waits for a member to confirm, because the person's identity did not report a
	// verified email equal to the invited one.
	Awaiting
)

// String is the outcome as the audit detail names it.
func (o Outcome) String() string {
	switch o {
	case Joined:
		return "joined"
	case Awaiting:
		return "awaiting"
	default:
		return "unknown"
	}
}

// Acceptance is an accepted invite's workspace and role.
type Acceptance struct {
	Outcome  Outcome
	TenantID uuid.UUID
	Slug     string
	Role     identity.Role
}

// Accept accepts the invite the mailed token names, consuming the token. The person joins at once
// when their identity reports a verified email equal to the invited one; otherwise a member must
// confirm (docs/design/identity.md, "Membership").
func (s *Service) Accept(ctx context.Context, p identity.Principal, token string) (Acceptance, error) {
	var out Acceptance
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		inv, err := s.consume(ctx, q, identity.HashToken(token))
		if err != nil {
			return err
		}
		if _, err := q.GetMemberRole(ctx, db.GetMemberRoleParams{TenantID: inv.TenantID, UserID: p.UserID}); err == nil {
			return ErrAlreadyMember
		} else if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("invite: read membership: %w", err)
		}
		signedIn, err := q.GetUserIdentity(ctx, p.IdentityID)
		if err != nil {
			return fmt.Errorf("invite: read identity: %w", err)
		}
		workspace, err := q.GetTenant(ctx, inv.TenantID)
		if err != nil {
			return fmt.Errorf("invite: read workspace: %w", err)
		}
		out = Acceptance{TenantID: inv.TenantID, Slug: workspace.Slug, Role: identity.Role(inv.Role)}
		accepted := acceptance(inv.ID, p.UserID, p.IdentityID)
		if !signedIn.EmailVerified || signedIn.Email == nil || !strings.EqualFold(*signedIn.Email, inv.Email) {
			out.Outcome = Awaiting
			if err := q.MarkInviteAwaitingConfirmation(ctx, db.MarkInviteAwaitingConfirmationParams(accepted)); err != nil {
				return err
			}
		} else {
			out.Outcome = Joined
			if err := join(ctx, q, inv, p.UserID, accepted); err != nil {
				return err
			}
		}
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &inv.TenantID, ActorID: p.UserID.String(), ActorKind: identity.AuditHuman,
			Action: "invite.accept", ResourceType: "workspace_invite", ResourceID: inv.ID.String(), Status: "success",
			Details: map[string]any{"identity_id": p.IdentityID.String(), "role": inv.Role, "outcome": out.Outcome.String()},
		})
	})
	return out, err
}

// consume spends the mail token once and returns its invite, locked, while it may be accepted.
func (s *Service) consume(ctx context.Context, q db.Querier, hash []byte) (db.WorkspaceInvite, error) {
	job, inviteID, err := spend(ctx, q, hash)
	if err != nil {
		return db.WorkspaceInvite{}, err
	}
	inv, err := q.LockInviteByID(ctx, inviteID)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.WorkspaceInvite{}, ErrNotFound
	}
	if err != nil {
		return db.WorkspaceInvite{}, fmt.Errorf("invite: lock: %w", err)
	}
	if !s.acceptable(inv, job) {
		return db.WorkspaceInvite{}, ErrNotFound
	}
	return inv, nil
}

// spend consumes an invite mail's token and returns the job and the invite it names.
func spend(ctx context.Context, q db.Querier, hash []byte) (db.SystemMailJob, uuid.UUID, error) {
	job, err := q.GetSystemMailJobByTokenHash(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SystemMailJob{}, uuid.Nil, ErrNotFound
	}
	if err != nil {
		return db.SystemMailJob{}, uuid.Nil, fmt.Errorf("invite: read token: %w", err)
	}
	if job.ResourceType == nil || *job.ResourceType != ResourceType || job.ResourceID == nil {
		return db.SystemMailJob{}, uuid.Nil, ErrNotFound
	}
	inviteID, err := uuid.Parse(*job.ResourceID)
	if err != nil {
		return db.SystemMailJob{}, uuid.Nil, ErrNotFound
	}
	_, err = q.ConsumeSystemMailJobToken(ctx, db.ConsumeSystemMailJobTokenParams{ID: job.ID, TokenHash: hash})
	if errors.Is(err, pgx.ErrNoRows) {
		return db.SystemMailJob{}, uuid.Nil, ErrNotFound
	}
	if err != nil {
		return db.SystemMailJob{}, uuid.Nil, fmt.Errorf("invite: consume token: %w", err)
	}
	return job, inviteID, nil
}

// acceptable reports whether the invite, named by the job, may still be accepted: it is the job's
// workspace's, pending, not already accepted by someone, and not expired.
func (s *Service) acceptable(inv db.WorkspaceInvite, job db.SystemMailJob) bool {
	return inv.TenantID == uuid.UUID(job.TenantID.Bytes) && inv.Status == "pending" && !inv.AcceptedBy.Valid &&
		s.now().Before(inv.ExpiresAt)
}

// Confirm confirms an acceptance that waits, making the person a member. Only an owner confirms an
// owner invite.
func (s *Service) Confirm(ctx context.Context, t tenant.Tenant, confirmer identity.Principal, id uuid.UUID) (db.GetMemberRow, error) {
	var member db.GetMemberRow
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.LockTenantMembers(ctx, t.ID); err != nil {
			return fmt.Errorf("invite: lock workspace: %w", err)
		}
		inv, err := q.LockInvite(ctx, db.LockInviteParams{TenantID: t.ID, ID: id})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("invite: lock: %w", err)
		}
		if inv.Status != "pending" || !inv.AcceptedBy.Valid {
			return ErrNotAwaiting
		}
		if identity.Role(inv.Role) == identity.RoleOwner && !isOwner(confirmer) {
			return ErrOwnerOnly
		}
		userID := uuid.UUID(inv.AcceptedBy.Bytes)
		accepted := acceptance(inv.ID, userID, uuid.UUID(inv.AcceptedIdentityID.Bytes))
		if err := join(ctx, q, inv, userID, accepted); err != nil {
			return err
		}
		actorID, actorKind := identity.AuditActor(confirmer)
		if err := identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &t.ID, ActorID: actorID, ActorKind: actorKind,
			Action: "invite.confirm", ResourceType: "workspace_invite", ResourceID: inv.ID.String(), Status: "success",
			Details: map[string]any{"member_id": userID.String(), "identity_id": uuid.UUID(inv.AcceptedIdentityID.Bytes).String(), "role": inv.Role},
		}); err != nil {
			return err
		}
		member, err = q.GetMember(ctx, db.GetMemberParams{TenantID: t.ID, UserID: userID})
		return err
	})
	return member, err
}

// join makes the user a member with the invite's role and marks the invite accepted.
func join(ctx context.Context, q db.Querier, inv db.WorkspaceInvite, userID uuid.UUID, accepted db.MarkInviteAcceptedParams) error {
	if _, err := q.CreateMember(ctx, db.CreateMemberParams{TenantID: inv.TenantID, UserID: userID, Role: inv.Role, InvitedBy: inv.InvitedBy}); err != nil {
		return fmt.Errorf("invite: add member: %w", err)
	}
	if err := q.MarkInviteAccepted(ctx, accepted); err != nil {
		return fmt.Errorf("invite: mark accepted: %w", err)
	}
	return nil
}

func acceptance(inviteID, userID, identityID uuid.UUID) db.MarkInviteAcceptedParams {
	return db.MarkInviteAcceptedParams{
		ID: inviteID, AcceptedBy: pgtype.UUID{Bytes: userID, Valid: true}, AcceptedIdentityID: pgtype.UUID{Bytes: identityID, Valid: true},
	}
}

// Status is an invite's status as the API shows it.
func Status(inv db.WorkspaceInvite, now time.Time) string {
	switch {
	case inv.Status != "pending":
		return inv.Status
	case inv.AcceptedBy.Valid:
		return "awaiting_confirmation"
	case !now.Before(inv.ExpiresAt):
		return "expired"
	default:
		return "pending"
	}
}
