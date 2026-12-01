// Package me is the control plane's resource for the signed-in person outside any workspace: who
// they are and where they belong, signing out, and creating a workspace they own.
package me

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/tenant"
	"corbie.sh/identity"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/systemmail"
)

// Store is what the operations read. *db.Queries implements it.
type Store interface {
	GetUser(ctx context.Context, id uuid.UUID) (db.User, error)
	ListMembershipsByUser(ctx context.Context, userID uuid.UUID) ([]db.ListMembershipsByUserRow, error)
	ListPendingInvitesByEmail(ctx context.Context, email string) ([]db.ListPendingInvitesByEmailRow, error)
}

// MailSettings is what the welcome message needs from the platform mail
// identity. A disabled platform mail queues nothing.
type MailSettings struct {
	Enabled          bool
	SupportAddress   string
	SiteBaseURL      string
	DashboardBaseURL string
}

// welcomeMailAttempts is how often the sender tries the welcome message, as the
// invite does.
const welcomeMailAttempts = 10

// Service holds the operations.
type Service struct {
	store Store
	tx    api.TxRunner
	mail  MailSettings
}

// Options are what a Service is built from. Store and Tx are required.
type Options struct {
	Store Store
	Tx    api.TxRunner
	Mail  MailSettings
}

// NewService checks the dependencies and returns the Service.
func NewService(opts Options) (*Service, error) {
	if opts.Store == nil || opts.Tx == nil {
		return nil, errors.New("me: store and transactions are required")
	}
	return &Service{store: opts.Store, tx: opts.Tx, mail: opts.Mail}, nil
}

// Me is the signed-in person, the workspaces they belong to, and the invites
// addressed to them.
type Me struct {
	User        db.User
	Memberships []db.ListMembershipsByUserRow
	Invites     []db.ListPendingInvitesByEmailRow
}

// Get returns the signed-in person, their memberships, and their pending
// invites. A user with no notification email has no invites to show.
func (s *Service) Get(ctx context.Context, p identity.Principal) (Me, error) {
	user, err := s.store.GetUser(ctx, p.UserID)
	if err != nil {
		return Me{}, fmt.Errorf("me: read user: %w", err)
	}
	memberships, err := s.store.ListMembershipsByUser(ctx, p.UserID)
	if err != nil {
		return Me{}, fmt.Errorf("me: list memberships: %w", err)
	}
	var invites []db.ListPendingInvitesByEmailRow
	if user.Email != nil && strings.TrimSpace(*user.Email) != "" {
		invites, err = s.store.ListPendingInvitesByEmail(ctx, *user.Email)
		if err != nil {
			return Me{}, fmt.Errorf("me: list pending invites: %w", err)
		}
	}
	return Me{User: user, Memberships: memberships, Invites: invites}, nil
}

// SignOut revokes the session the request was made with and records the event.
func (s *Service) SignOut(ctx context.Context, p identity.Principal) error {
	return s.tx.RunInTx(ctx, func(q db.Querier) error {
		if err := q.RevokeAuthSession(ctx, p.SessionID); err != nil {
			return fmt.Errorf("me: revoke session: %w", err)
		}
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			ActorID: p.UserID.String(), ActorKind: identity.AuditHuman,
			Action: "session.sign_out", ResourceType: "session", ResourceID: p.SessionID.String(), Status: "success",
		})
	})
}

// CreateWorkspace creates an active workspace with the person as its first owner, together.
func (s *Service) CreateWorkspace(ctx context.Context, p identity.Principal, slug string) (tenant.Tenant, error) {
	var created tenant.Tenant
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		row, err := q.CreateTenant(ctx, slug)
		if api.IsUniqueViolation(err) {
			return tenant.ErrSlugTaken
		}
		if err != nil {
			return fmt.Errorf("me: create workspace: %w", err)
		}
		if _, err := q.CreateMember(ctx, db.CreateMemberParams{TenantID: row.ID, UserID: p.UserID, Role: string(identity.RoleOwner)}); err != nil {
			return fmt.Errorf("me: add the first owner: %w", err)
		}
		if err := s.enqueueWelcome(ctx, q, row, p.UserID); err != nil {
			return err
		}
		created = tenant.Tenant{ID: row.ID, Slug: row.Slug, State: tenant.Active, CreatedAt: row.CreatedAt.Time.UTC()}
		return nil
	})
	return created, err
}

// enqueueWelcome queues the workspace's one setup message in the creating
// transaction. A user with no notification address gets none.
func (s *Service) enqueueWelcome(ctx context.Context, q db.Querier, workspace db.Tenant, userID uuid.UUID) error {
	if !s.mail.Enabled {
		return nil
	}
	user, err := q.GetUser(ctx, userID)
	if err != nil {
		return fmt.Errorf("me: read owner for the welcome message: %w", err)
	}
	if user.Email == nil || strings.TrimSpace(*user.Email) == "" {
		return nil
	}
	dashboard := strings.TrimRight(strings.TrimSpace(s.mail.DashboardBaseURL), "/")
	workspaceURL := dashboard + "/workspaces/" + workspace.Slug
	payload, err := json.Marshal(systemmail.WorkspaceWelcomeMessage{
		Base: systemmail.Base{
			SupportEmail: s.mail.SupportAddress,
			SiteURL:      s.mail.SiteBaseURL,
			DashboardURL: workspaceURL,
			Status:       systemmail.Status{Label: "Workspace ready", Tone: "positive"},
			Facts: []systemmail.Fact{
				{Label: "Workspace", Value: workspace.Slug},
				{Label: "Your role", Value: "Owner"},
			},
			CTA: systemmail.CTA{Label: "Open your workspace", URL: workspaceURL},
		},
		WorkspaceName: workspace.Slug,
	})
	if err != nil {
		return fmt.Errorf("me: encode the welcome message: %w", err)
	}
	slug := workspace.Slug
	_, err = q.EnqueueSystemMailJob(ctx, db.EnqueueSystemMailJobParams{
		Kind:        string(systemmail.KindWorkspaceWelcome),
		DedupeKey:   "workspace_welcome:" + workspace.ID.String(),
		TenantID:    pgtype.UUID{Bytes: workspace.ID, Valid: true},
		TenantSlug:  &slug,
		Recipient:   *user.Email,
		Payload:     payload,
		MaxAttempts: welcomeMailAttempts,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("me: queue the welcome message: %w", err)
	}
	return nil
}
