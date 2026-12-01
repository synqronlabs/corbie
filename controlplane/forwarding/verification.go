package forwarding

import (
	"context"
	"encoding/json"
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
	"corbie.sh/systemmail"
)

// SendVerification queues another confirmation message for a pending destination, replacing the
// reminder the previous request queued. A destination that is already verified, a request inside
// the cooldown, and a workspace past its mail limit are refused.
func (s *Service) SendVerification(ctx context.Context, t tenant.Tenant, id uuid.UUID) (Destination, error) {
	if !s.mailEnabled {
		return Destination{}, ErrVerificationUnavailable
	}
	err := s.tx.RunInTx(ctx, func(q db.Querier) error {
		if err := lockTenant(ctx, q, t.ID); err != nil {
			return err
		}
		destination, err := q.LockSMTPForwardDestinationByTenant(ctx, db.LockSMTPForwardDestinationByTenantParams{ID: id, TenantID: t.ID})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("forwarding: lock destination: %w", err)
		}
		if destination.VerificationStatus == "verified" {
			return ErrAlreadyVerified
		}
		if err := s.checkCooldown(ctx, q, id); err != nil {
			return err
		}
		if err := s.checkLimit(ctx, q, t.ID); err != nil {
			return err
		}
		if err := cancel(ctx, q, id); err != nil {
			return err
		}
		// A manual resend is a fresh intent, so its dedupe key carries the moment it was
		// requested rather than the destination alone.
		key := "forwarding_destination_verification:" + id.String() + ":" + s.now().UTC().Format(time.RFC3339Nano)
		return s.enqueue(ctx, q, t, destination, key)
	})
	if err != nil {
		return Destination{}, err
	}
	return s.Get(ctx, t, id)
}

// Confirm spends a mailed confirmation token exactly once and verifies the destination it names. An
// unknown, expired, superseded, or already spent token reports false rather than an error, so the
// public endpoint never discloses whether a destination exists.
func (s *Service) Confirm(ctx context.Context, token string) (bool, error) {
	hash := identity.HashToken(strings.TrimSpace(token))
	job, err := s.store.GetSystemMailJobByTokenHash(ctx, hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("forwarding: read verification token: %w", err)
	}
	if !s.confirmable(job) {
		return false, nil
	}
	destinationID, err := uuid.Parse(*job.ResourceID)
	if err != nil {
		return false, nil
	}
	confirmed := false
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		if _, err := q.ConsumeSystemMailJobToken(ctx, db.ConsumeSystemMailJobTokenParams{ID: job.ID, TokenHash: hash}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				// Already spent, or expired between the read and this statement.
				return nil
			}
			return fmt.Errorf("forwarding: consume verification token: %w", err)
		}
		if _, err := q.VerifySMTPForwardDestinationByEmail(ctx, db.VerifySMTPForwardDestinationByEmailParams{
			ID: destinationID, TenantID: uuid.UUID(job.TenantID.Bytes),
		}); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				// The destination was deleted or verified already.
				return nil
			}
			return fmt.Errorf("forwarding: verify by email: %w", err)
		}
		confirmed = true
		return nil
	})
	if err != nil {
		return false, err
	}
	return confirmed, nil
}

// confirmable reports whether a mail job carries a live token of the forwarding kind for a
// destination. Another kind's token is not a confirmation, even if its resource identifier happens
// to parse as a destination ID.
func (s *Service) confirmable(job db.SystemMailJob) bool {
	if !job.TokenExpiresAt.Valid || !job.TokenExpiresAt.Time.After(s.now().UTC()) {
		return false
	}
	if job.Kind != mailKind || job.ResourceType == nil || *job.ResourceType != resourceType {
		return false
	}
	return job.TenantID.Valid && job.ResourceID != nil
}

// PlatformVerify marks a pending destination verified through the platform override, recording the
// administrator's reason, cancelling any queued reminder, and revoking a link already sent.
func (s *Service) PlatformVerify(ctx context.Context, p identity.Principal, slug string, id uuid.UUID, reason string) (Destination, error) {
	reason, err := normalizeReason(reason)
	if err != nil {
		return Destination{}, err
	}
	if p.Kind == 0 {
		return Destination{}, ErrPlatformAdminRequired
	}
	workspace, err := s.store.GetTenantBySlug(ctx, slug)
	if errors.Is(err, pgx.ErrNoRows) {
		return Destination{}, tenant.ErrNotFound
	}
	if err != nil {
		return Destination{}, fmt.Errorf("forwarding: read workspace: %w", err)
	}
	actorID, actorKind := identity.AuditActor(p)
	var verified db.SmtpForwardDestination
	err = s.tx.RunInTx(ctx, func(q db.Querier) error {
		row, err := q.VerifySMTPForwardDestinationByPlatform(ctx, db.VerifySMTPForwardDestinationByPlatformParams{
			PrincipalID: &actorID, Reason: &reason, ID: id, TenantID: workspace.ID,
		})
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPendingNotFound
		}
		if err != nil {
			return fmt.Errorf("forwarding: verify by platform: %w", err)
		}
		verified = row
		if err := cancel(ctx, q, id); err != nil {
			return err
		}
		return identity.RecordAudit(ctx, q, identity.AuditEvent{
			TenantID: &workspace.ID, ActorID: actorID, ActorKind: actorKind,
			Action: "smtp_forward_destination.platform_verify", ResourceType: resourceType, ResourceID: id.String(),
			Status: "success", Details: map[string]any{"reason": reason, "verification_method": "platform_override"},
		})
	})
	if err != nil {
		return Destination{}, err
	}
	destination := fromRow(verified)
	destination.DeliveryStatus = "superseded"
	return destination, nil
}

// checkLimit refuses a verification request once the workspace has queued its window's messages.
func (s *Service) checkLimit(ctx context.Context, q db.Querier, tenantID uuid.UUID) error {
	count, err := q.CountRecentSystemMailJobsByTenant(ctx, db.CountRecentSystemMailJobsByTenantParams{
		TenantID: pgtype.UUID{Bytes: tenantID, Valid: true}, Kind: mailKind,
		CreatedAfter: s.now().UTC().Add(-verificationWindow),
	})
	if err != nil {
		return fmt.Errorf("forwarding: count verification mail: %w", err)
	}
	if count >= verificationLimit {
		return ErrVerificationRateLimited
	}
	return nil
}

// checkCooldown refuses a resend that follows the last one too closely.
func (s *Service) checkCooldown(ctx context.Context, q db.Querier, destinationID uuid.UUID) error {
	resource, id := resourceType, destinationID.String()
	latest, err := q.GetLatestSystemMailJobByResource(ctx, db.GetLatestSystemMailJobByResourceParams{ResourceType: &resource, ResourceID: &id})
	switch {
	case err == nil && s.now().UTC().Sub(latest.CreatedAt) < verificationCooldown:
		return ErrVerificationCooldown
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return fmt.Errorf("forwarding: read latest verification mail: %w", err)
	}
	return nil
}

// enqueue queues one confirmation message for a destination. The queue's conflict on the kind and
// dedupe key is the idempotency that keeps a retried request from sending twice.
func (s *Service) enqueue(ctx context.Context, q db.Querier, t tenant.Tenant, destination db.SmtpForwardDestination, dedupeKey string) error {
	payload, err := json.Marshal(systemmail.ForwardingVerificationPayload{
		EmailAddress: destination.EmailAddress, Reference: destination.DestinationRef,
	})
	if err != nil {
		return fmt.Errorf("forwarding: encode verification payload: %w", err)
	}
	slug := t.Slug
	kind, id := resourceType, destination.ID.String()
	available := s.now().UTC()
	if _, err := q.EnqueueSystemMailJob(ctx, db.EnqueueSystemMailJobParams{
		Kind: mailKind, DedupeKey: dedupeKey,
		TenantID: pgtype.UUID{Bytes: t.ID, Valid: true}, TenantSlug: &slug,
		Recipient: destination.EmailAddress, Payload: payload,
		ResourceType: &kind, ResourceID: &id, MaxAttempts: mailAttempts,
		AvailableAt: pgtype.Timestamptz{Time: available, Valid: true},
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("forwarding: enqueue verification: %w", err)
	}
	return nil
}

// cancel drops a queued reminder that a newer request or a verification replaces, and revokes the
// token of one already sent, so a superseded link stops working.
func cancel(ctx context.Context, q db.Querier, destinationID uuid.UUID) error {
	resource, id := resourceType, destinationID.String()
	if err := q.CancelPendingSystemMailJobsByResource(ctx, db.CancelPendingSystemMailJobsByResourceParams{ResourceType: &resource, ResourceID: &id}); err != nil {
		return fmt.Errorf("forwarding: cancel queued verification: %w", err)
	}
	if err := q.ClearSystemMailJobTokensByResource(ctx, db.ClearSystemMailJobTokensByResourceParams{ResourceType: &resource, ResourceID: &id}); err != nil {
		return fmt.Errorf("forwarding: revoke verification token: %w", err)
	}
	return nil
}
