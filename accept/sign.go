// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package accept

import (
	"context"
	"crypto"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"uuid"

	"github.com/synqronlabs/raven/arc"
	"github.com/synqronlabs/raven/dkim"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	otelmetric "go.opentelemetry.io/otel/metric"

	ravenmail "github.com/synqronlabs/raven/mail"

	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/delivery/relaygrant"
	"corbie.sh/delivery/smtp"
	"corbie.sh/mail/feedbacktoken"
	db "corbie.sh/store/postgres/gen"
)

// SignerStore is what MailSigner reads and writes in Postgres: the signing domain, and the feedback
// and SRS references a task's header block and envelope point to.
type SignerStore interface {
	GetDomainByName(ctx context.Context, arg db.GetDomainByNameParams) (db.Domain, error)
	InsertFeedbackDeliveryRef(ctx context.Context, arg db.InsertFeedbackDeliveryRefParams) (db.FeedbackDeliveryRef, error)
	UpsertForwardingSRSRef(ctx context.Context, arg db.UpsertForwardingSRSRefParams) (db.ForwardingSrsRef, error)
}

// DKIMKeys reads a workspace domain's DKIM private keys, by selector field. *secrets.VaultDomainKeyStore
// implements it.
type DKIMKeys interface {
	GetDKIMPrivateKeys(ctx context.Context, tenantID, domainID uuid.UUID) (map[string]string, error)
}

// SenderRewriter rewrites a forwarded message's reverse path with SRS. *srs.Rewriter implements it.
type SenderRewriter interface {
	ForwardOpaque(address, forwardingContext string, now time.Time) (string, []byte, error)
}

// SignerConfig configures a MailSigner. Feedback is optional: without it, tasks carry no feedback
// token and no one-click unsubscribe headers. RelayGrants is required to sign a smarthost relay
// task, which is refused without it.
type SignerConfig struct {
	Store       SignerStore
	Keys        DKIMKeys
	Forwarding  config.SMTPForwarding
	SRS         SenderRewriter
	Feedback    *feedbacktoken.Signer
	RelayGrants *relaygrant.Signer
}

// MailSigner is the Signer of the SMTP services. For an SMTP task it builds the header block its
// signing policy asks for: a workspace DKIM signature over the feedback token and one-click
// unsubscribe headers it adds (standard), an ARC set with an SRS reverse path (forward), the
// platform DSN signature (platform DSN), or only the feedback headers (passthrough). Other tasks
// carry no per-recipient headers.
type MailSigner struct {
	store           SignerStore
	keys            DKIMKeys
	srs             SenderRewriter
	feedback        *feedbacktoken.Signer
	grants          *relaygrant.Signer
	platform        platformIdentity
	signingFailures otelmetric.Int64Counter
}

// platformIdentity is the platform's own signing identity, for ARC and for the DSNs it generates.
type platformIdentity struct {
	domain      string
	authServ    string
	arcSelector string
	arcKey      crypto.Signer
	dsnSelector string
	dsnKey      crypto.Signer
}

// NewMailSigner returns a MailSigner. The platform ARC and DSN identities, the store, the DKIM keys,
// and the SRS rewriter are required.
func NewMailSigner(cfg SignerConfig) (*MailSigner, error) {
	if cfg.Store == nil || cfg.Keys == nil || cfg.SRS == nil {
		return nil, errors.New("accept: signer store, DKIM keys, and SRS rewriter are required")
	}
	platform, err := newPlatformIdentity(cfg.Forwarding)
	if err != nil {
		return nil, err
	}
	failures, err := otel.Meter("corbie.sh/accept").Int64Counter(
		"corbie.accept.dkim_sign_failures",
		otelmetric.WithDescription("Workspace DKIM signing failures by domain; repeated failures for one domain mean its key or Vault read is broken."),
	)
	if err != nil {
		return nil, fmt.Errorf("accept: create DKIM failure counter: %w", err)
	}
	return &MailSigner{
		store: cfg.Store, keys: cfg.Keys, srs: cfg.SRS, feedback: cfg.Feedback,
		grants: cfg.RelayGrants, platform: platform, signingFailures: failures,
	}, nil
}

func newPlatformIdentity(forwarding config.SMTPForwarding) (platformIdentity, error) {
	id := platformIdentity{
		domain:      normalizeDomain(forwarding.Domain),
		arcSelector: strings.TrimSpace(forwarding.ARC.Selector),
		dsnSelector: strings.TrimSpace(forwarding.DSN.Selector),
		authServ:    normalizeDomain(forwarding.ARC.AuthServID),
	}
	switch {
	case id.domain == "":
		return platformIdentity{}, errors.New("accept: platform signing domain is empty")
	case id.arcSelector == "":
		return platformIdentity{}, errors.New("accept: platform ARC selector is empty")
	case id.dsnSelector == "":
		return platformIdentity{}, errors.New("accept: platform DSN selector is empty")
	}
	if id.authServ == "" {
		id.authServ = id.domain
	}
	var err error
	if id.arcKey, err = parsePrivateKeyPEM(forwarding.ARC.PrivateKey); err != nil {
		return platformIdentity{}, fmt.Errorf("accept: platform ARC key: %w", err)
	}
	if id.dsnKey, err = parsePrivateKeyPEM(forwarding.DSN.PrivateKey); err != nil {
		return platformIdentity{}, fmt.Errorf("accept: platform DSN key: %w", err)
	}
	return id, nil
}

// Sign implements Signer.
func (s *MailSigner) Sign(ctx context.Context, msg Message, task *Task) error {
	smtp, ok := task.Message.(*corbiev1.SmtpEgressTask)
	if !ok {
		return nil
	}
	file, err := os.Open(msg.Path)
	if err != nil {
		return fmt.Errorf("open message: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("stat message: %w", err)
	}
	section, err := readHeaderSection(file)
	if err != nil {
		return err
	}
	// The service may have set headers for this recipient alone, such as its Message-ID. They stay
	// at the bottom of the block, and the signature covers them.
	preset := string(smtp.GetHeaderBlock())
	message := signedMessage{
		file: file, size: info.Size(), acceptedAt: msg.AcceptedAt, prefix: preset,
		headers: ravenmail.ParseHeaders([]byte(preset + section)),
	}
	block, ref, err := s.headerBlock(ctx, smtp, message)
	if err != nil {
		return err
	}
	smtp.HeaderBlock = []byte(block + preset)
	ref.apply(smtp)
	if err := s.rewriteForwardedSender(ctx, smtp, msg.AcceptedAt); err != nil {
		return err
	}
	return s.grantRelay(smtp)
}

// grantRelay signs the grant a smarthost relay task carries, valid until the task's deadline.
func (s *MailSigner) grantRelay(task *corbiev1.SmtpEgressTask) error {
	relay := task.GetDeliveryTarget().GetSmarthostRelay()
	if relay == nil {
		return nil
	}
	if s.grants == nil {
		return errors.New("accept: relay grants are not configured, so a smarthost relay cannot be accepted")
	}
	tenantID, err := uuid.Parse(task.GetMetadata().GetTenantId())
	if err != nil {
		return fmt.Errorf("parse relay task tenant id: %w", err)
	}
	deadline, err := smtp.EffectiveDeadline(task)
	if err != nil {
		return fmt.Errorf("relay task deadline: %w", err)
	}
	grant, err := s.grants.Sign(relaygrant.Grant{
		TenantID: tenantID, RelayRef: relay.GetRelayRef(), TaskID: task.GetMetadata().GetTaskId(), Expires: deadline,
	})
	if err != nil {
		return fmt.Errorf("sign relay grant: %w", err)
	}
	relay.Grant = grant
	return nil
}

// headerBlock returns the headers the signer adds to the task, with the signature its policy asks
// for on top, covering them and whatever the task already carried.
func (s *MailSigner) headerBlock(ctx context.Context, task *corbiev1.SmtpEgressTask, message signedMessage) (string, *feedbackRef, error) {
	added, ref, err := s.addFeedback(ctx, task, message)
	if err != nil {
		return "", nil, err
	}
	var signature string
	switch task.GetSigningPolicy() {
	case corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH:
	case corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD:
		signature, err = s.sealARC(task, message)
	case corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD:
		signature, err = s.signDKIM(ctx, task, message.withPrefix(added))
	case corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PLATFORM_DSN:
		signature, err = s.platform.signDSN(message.withPrefix(added))
	default:
		return "", nil, fmt.Errorf("accept: unsupported signing policy %v", task.GetSigningPolicy())
	}
	if err != nil {
		return "", nil, fmt.Errorf("accept: sign task: %w", err)
	}
	return signature + added, ref, nil
}

// signDKIM signs with the workspace's active DKIM key for the task's signing domain: its explicit
// one for generated mail with a null reverse path, otherwise the reverse path's domain.
func (s *MailSigner) signDKIM(ctx context.Context, task *corbiev1.SmtpEgressTask, message signedMessage) (_ string, err error) {
	domainName := normalizeDomain(task.GetStandardSigningDomain())
	if domainName == "" {
		domainName = envelopeDomain(task.GetPayload().GetEnvelope().GetMailFrom())
	}
	defer func() {
		if err == nil {
			return
		}
		if s.signingFailures != nil {
			// The domain stays out of the label: every customer domain would be its own series.
			// The returned error names it for the log.
			s.signingFailures.Add(ctx, 1, otelmetric.WithAttributes(
				attribute.String("signing_policy", task.GetSigningPolicy().String()),
			))
		}
	}()
	tenantID, err := uuid.Parse(task.GetMetadata().GetTenantId())
	if err != nil {
		return "", fmt.Errorf("parse tenant ID for DKIM: %w", err)
	}
	if domainName == "" {
		return "", errors.New("no sender domain for DKIM")
	}
	domain, err := s.store.GetDomainByName(ctx, db.GetDomainByNameParams{TenantID: tenantID, DomainName: domainName})
	if err != nil {
		return "", fmt.Errorf("resolve DKIM domain %q: %w", domainName, err)
	}
	if !domain.SendingEnabled {
		return "", fmt.Errorf("DKIM domain %q is not enabled for outbound sending", domainName)
	}
	selector := activeDKIMSelector(domain)
	keys, err := s.keys.GetDKIMPrivateKeys(ctx, tenantID, domain.ID)
	if err != nil {
		return "", err
	}
	key, err := parsePrivateKeyPEM(keys[selector+"_private_key"])
	if err != nil {
		return "", fmt.Errorf("DKIM key for selector %q: %w", selector, err)
	}
	return newDKIMSigner(domain.DomainName, selector, key).SignReader(message.reader(), message.length())
}

func (s *MailSigner) sealARC(task *corbiev1.SmtpEgressTask, message signedMessage) (string, error) {
	sealContext := task.GetArcSealContext()
	if sealContext == nil {
		return "", errors.New("ARC sealing context is missing")
	}
	sealer := &arc.Sealer{Domain: s.platform.domain, Selector: s.platform.arcSelector, PrivateKey: s.platform.arcKey}
	result, err := sealer.SealReader(message.reader(), message.length(), s.platform.authServ,
		sealContext.GetAuthenticationResults(), arcChainStatus(sealContext.GetChainValidation()))
	if err != nil {
		return "", err
	}
	return result.Seal + "\r\n" + result.MessageSignature + "\r\n" + result.AuthenticationResults + "\r\n", nil
}

func (p platformIdentity) signDSN(message signedMessage) (string, error) {
	return newDKIMSigner(p.domain, p.dsnSelector, p.dsnKey).SignReader(message.reader(), message.length())
}

// signedHeaderNames are the headers a DKIM signature covers: raven's defaults plus the headers the
// header block adds, which RFC 8058 requires the signature to cover.
var signedHeaderNames = append(append([]string(nil), dkim.DefaultSignedHeaders...),
	feedbacktoken.ListUnsubscribeHeader, feedbacktoken.ListUnsubscribePostHeader, feedbackIDHeader)

func newDKIMSigner(domain, selector string, key crypto.Signer) *dkim.Signer {
	return &dkim.Signer{
		Domain:                 domain,
		Selector:               selector,
		PrivateKey:             key,
		Headers:                signedHeaderNames,
		HeaderCanonicalization: dkim.CanonRelaxed,
		BodyCanonicalization:   dkim.CanonRelaxed,
		Hash:                   "sha256",
		OversignHeaders:        true,
	}
}

func activeDKIMSelector(domain db.Domain) string {
	if domain.DkimActiveSelector != nil && strings.TrimSpace(*domain.DkimActiveSelector) != "" {
		return strings.TrimSpace(*domain.DkimActiveSelector)
	}
	return "s1"
}

func arcChainStatus(value corbiev1.ArcChainValidationStatus) arc.ChainValidationStatus {
	switch value {
	case corbiev1.ArcChainValidationStatus_ARC_CHAIN_VALIDATION_STATUS_PASS:
		return arc.ChainValidationPass
	case corbiev1.ArcChainValidationStatus_ARC_CHAIN_VALIDATION_STATUS_FAIL:
		return arc.ChainValidationFail
	default:
		return arc.ChainValidationNone
	}
}

func parsePrivateKeyPEM(value string) (crypto.Signer, error) {
	block, _ := pem.Decode([]byte(value))
	if block == nil {
		return nil, errors.New("private key PEM is invalid")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("parse private key: %w", err)
	}
	signer, ok := parsed.(crypto.Signer)
	if !ok {
		return nil, fmt.Errorf("private key type %T cannot sign", parsed)
	}
	return signer, nil
}
