// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"fmt"

	"uuid"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/delivery/relaygrant"
	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/srs"
	"corbie.sh/notify"
	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
)

// The SMTP services, mta and submission, accept mail through the same path, built here.

// acceptorDeps is what the accept path of an SMTP service is built from.
type acceptorDeps struct {
	bus       *bus.Client
	vault     *config.ManagedVaultClient
	mountPath string
	queries   *db.Queries
}

// newAcceptor opens the spool and builds the accept path that source records its ledger facts as:
// the signer with the platform's identity and the workspaces' DKIM keys, and pool choice over
// Postgres.
func (d acceptorDeps) newAcceptor(ctx context.Context, source string, cfg *config.App, acceptCfg config.Accept) (*accept.Acceptor, error) {
	store, err := spool.Open(ctx, d.bus.JetStream())
	if err != nil {
		return nil, fmt.Errorf("open spool: %w", err)
	}
	keys, err := secrets.NewVaultDomainKeyStore(d.vault.Client(), d.mountPath)
	if err != nil {
		return nil, fmt.Errorf("open domain key store: %w", err)
	}
	rewriter, err := newPlatformSRSRewriter(acceptCfg.PlatformSigning)
	if err != nil {
		return nil, err
	}
	oneClick, err := newOneClickSigner(cfg)
	if err != nil {
		return nil, err
	}
	grants, err := newRelayGrantSigner(acceptCfg.RelayGrants)
	if err != nil {
		return nil, err
	}
	signer, err := accept.NewMailSigner(accept.SignerConfig{
		Store: d.queries, Keys: keys, Forwarding: acceptCfg.PlatformSigning, SRS: rewriter, Feedback: oneClick,
		RelayGrants: grants,
	})
	if err != nil {
		return nil, fmt.Errorf("configure signer: %w", err)
	}
	acceptor, err := accept.New(source, store, d.bus, d.queries, signer, suppressionLookup{queries: d.queries})
	if err != nil {
		return nil, fmt.Errorf("configure accept path: %w", err)
	}
	return acceptor, nil
}

// suppressionQuerier is the generated query the accept path's suppression check needs.
type suppressionQuerier interface {
	ListSuppressedRecipients(ctx context.Context, arg db.ListSuppressedRecipientsParams) ([]db.ListSuppressedRecipientsRow, error)
}

// suppressionLookup reads the accept path's batch suppression check from Postgres.
type suppressionLookup struct {
	queries suppressionQuerier
}

// SuppressedRecipients returns the tenant and global suppressions among canonicalRecipients. A
// global suppression wins when both lists contain the recipient, matching the edge agent's order.
func (l suppressionLookup) SuppressedRecipients(ctx context.Context, tenantID uuid.UUID, canonicalRecipients []string) (map[string]accept.Suppression, error) {
	rows, err := l.queries.ListSuppressedRecipients(ctx, db.ListSuppressedRecipientsParams{
		TenantID: tenantID, CanonicalEmailAddresses: canonicalRecipients,
	})
	if err != nil {
		return nil, fmt.Errorf("list suppressed recipients: %w", err)
	}
	out := make(map[string]accept.Suppression, len(rows))
	for _, row := range rows {
		suppression := accept.Suppression{
			Scope:         row.Scope,
			FeedbackCount: uint64(row.FeedbackCount), // #nosec G115 -- feedback_count is a non-negative DB count
		}
		if row.Reason != nil {
			suppression.Reason = *row.Reason
		}
		switch row.Scope {
		case "global":
			suppression.Cause = events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST
		case "tenant":
			suppression.Cause = events.SuppressionCause_SUPPRESSION_CAUSE_TENANT_LIST
		default:
			continue
		}
		if existing, ok := out[row.CanonicalEmailAddress]; ok &&
			existing.Cause == events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST {
			continue
		}
		out[row.CanonicalEmailAddress] = suppression
	}
	return out, nil
}

// newRelayGrantSigner builds the signer of relay grants from its key ring.
func newRelayGrantSigner(ring config.HMACKeyRing) (*relaygrant.Signer, error) {
	keys := relaygrant.Keys{ActiveKID: ring.ActiveKID, Keys: make(map[string][]byte, len(ring.Keys))}
	for _, key := range ring.Keys {
		keys.Keys[key.KID] = []byte(key.Secret)
	}
	signer, err := relaygrant.NewSigner(keys)
	if err != nil {
		return nil, fmt.Errorf("accept.relay_grants: %w", err)
	}
	return signer, nil
}

// newPlatformSRSRewriter builds the SRS rewriter of forwarded mail from the platform's key ring:
// the active key signs, and every key verifies.
func newPlatformSRSRewriter(signing config.SMTPForwarding) (*srs.Rewriter, error) {
	var active []byte
	verification := make([][]byte, 0, len(signing.SRS.Keys))
	for _, key := range signing.SRS.Keys {
		if key.KID == signing.SRS.ActiveKID {
			active = []byte(key.Secret)
			continue
		}
		verification = append(verification, []byte(key.Secret))
	}
	if len(active) == 0 {
		return nil, fmt.Errorf("accept.platform_signing.srs: active kid %q is not configured", signing.SRS.ActiveKID)
	}
	rewriter, err := srs.New(signing.Domain, active, verification...)
	if err != nil {
		return nil, fmt.Errorf("configure SRS rewriter: %w", err)
	}
	return rewriter, nil
}

// newOneClickSigner returns the one-click unsubscribe signer when one-click is configured; without
// it, tasks carry no feedback token and no one-click headers.
func newOneClickSigner(cfg *config.App) (*feedbacktoken.Signer, error) {
	feedbackCfg, enabled, err := config.ResolveSMTPFeedbackProducer(cfg.Env, cfg.SMTPFeedback)
	if err != nil {
		return nil, fmt.Errorf("resolve smtp feedback producer: %w", err)
	}
	if !enabled {
		return nil, nil
	}
	oneClick := feedbackCfg.OneClick
	keys := make([]feedbacktoken.Key, 0, len(oneClick.Signing.Keys))
	for _, key := range oneClick.Signing.Keys {
		keys = append(keys, feedbacktoken.Key{KID: key.KID, Secret: key.Secret})
	}
	signer, err := feedbacktoken.NewSigner(feedbacktoken.Options{
		BaseURL: oneClick.BaseURL, TokenIssuer: oneClick.TokenIssuer, TokenAudience: oneClick.TokenAudience,
		TokenTTLSeconds: oneClick.TokenTTLSeconds, ActiveKID: oneClick.Signing.ActiveKID, Keys: keys,
	})
	if err != nil {
		return nil, fmt.Errorf("configure one-click signer: %w", err)
	}
	return signer, nil
}

// newAcceptedNotifications builds the accepted-event producer: payloads with raw-message access, sent
// to listeners that have notifications enabled.
func newAcceptedNotifications(client *bus.Client, queries *db.Queries, cfg config.MailNotify) (notify.ProducerOptions, error) {
	resolved, err := config.ResolveMailNotify(cfg)
	if err != nil {
		return notify.ProducerOptions{}, fmt.Errorf("resolve mail notification config: %w", err)
	}
	builder, err := notify.BuilderFromConfig(resolved)
	if err != nil {
		return notify.ProducerOptions{}, fmt.Errorf("create mail notification payload builder: %w", err)
	}
	publisher, err := notify.NewPublisher(client, func(ctx context.Context, tenantID, listenerID string) (bool, error) {
		tenant, err := uuid.Parse(tenantID)
		if err != nil {
			return false, err
		}
		listener, err := uuid.Parse(listenerID)
		if err != nil {
			return false, err
		}
		return queries.GetListenerPublishesNotifications(ctx, db.GetListenerPublishesNotificationsParams{TenantID: tenant, ID: listener})
	})
	if err != nil {
		return notify.ProducerOptions{}, fmt.Errorf("create mail notification publisher: %w", err)
	}
	return notify.ProducerOptions{Builder: builder, Publisher: publisher}, nil
}
