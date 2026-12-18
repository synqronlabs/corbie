// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package accept_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/dkim"
	ravendns "github.com/synqronlabs/raven/dns"

	"corbie.sh/accept"
	corbiev1 "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/delivery/relaygrant"
	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/srs"
	db "corbie.sh/store/postgres/gen"
)

const signMessage = "From: Sender <sender@example.test>\r\nTo: user@remote.test\r\nSubject: hello\r\n" +
	"Date: Sun, 29 Nov 2026 10:00:00 +0000\r\nMessage-ID: <m1@example.test>\r\n\r\nbody line\r\n"

// sharedMessage is a message whose Message-ID travels in each task, as submission stores mail for
// several recipients.
const sharedMessage = "From: Sender <sender@example.test>\r\nTo: a@remote.test, b@remote.test\r\n" +
	"Subject: hello\r\nDate: Sun, 29 Nov 2026 10:00:00 +0000\r\n\r\nbody line\r\n"

type signStore struct {
	domainErr error
	domains   map[string]db.Domain
	feedback  []db.InsertFeedbackDeliveryRefParams
	srsRefs   []db.UpsertForwardingSRSRefParams
}

func (s *signStore) GetDomainByName(_ context.Context, arg db.GetDomainByNameParams) (db.Domain, error) {
	if s.domainErr != nil {
		return db.Domain{}, s.domainErr
	}
	domain, ok := s.domains[arg.DomainName]
	if !ok || domain.TenantID != arg.TenantID {
		return db.Domain{}, pgx.ErrNoRows
	}
	return domain, nil
}

func (s *signStore) InsertFeedbackDeliveryRef(_ context.Context, arg db.InsertFeedbackDeliveryRefParams) (db.FeedbackDeliveryRef, error) {
	s.feedback = append(s.feedback, arg)
	return db.FeedbackDeliveryRef{}, nil
}

func (s *signStore) UpsertForwardingSRSRef(_ context.Context, arg db.UpsertForwardingSRSRefParams) (db.ForwardingSrsRef, error) {
	s.srsRefs = append(s.srsRefs, arg)
	return db.ForwardingSrsRef{}, nil
}

type signKeys struct {
	pem    string
	called bool
}

func (k *signKeys) GetDKIMPrivateKeys(context.Context, uuid.UUID, uuid.UUID) (map[string]string, error) {
	k.called = true
	return map[string]string{"s1_private_key": k.pem}, nil
}

type signFixture struct {
	tenantID uuid.UUID
	store    *signStore
	keys     *signKeys
	key      *rsa.PrivateKey
	signer   *accept.MailSigner
	grants   *relaygrant.Signer
	msg      accept.Message
}

func newSignFixture(t *testing.T, withFeedback bool) *signFixture {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	keyPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	f := &signFixture{tenantID: uuid.New(), keys: &signKeys{pem: keyPEM}, key: key}
	selector, verified := "s1", "verified"
	f.store = &signStore{domains: map[string]db.Domain{"example.test": {
		ID: uuid.New(), TenantID: f.tenantID, DomainName: "example.test", SendingEnabled: true,
		Status: &verified, DkimActiveSelector: &selector,
	}}}
	rewriter, err := srs.New("forward.example.test", []byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	cfg := accept.SignerConfig{
		Store: f.store, Keys: f.keys, SRS: rewriter,
		Forwarding: config.SMTPForwarding{
			Domain: "forward.example.test",
			ARC:    config.SMTPForwardingARC{Selector: "arc1", AuthServID: "mx.example.test", PrivateKey: keyPEM},
			DSN:    config.SMTPForwardingDSN{Selector: "dsn1", PrivateKey: keyPEM},
		},
	}
	if withFeedback {
		cfg.Feedback, err = feedbacktoken.NewSigner(feedbacktoken.Options{
			BaseURL: "https://feedback.example.test", ActiveKID: "k1",
			Keys: []feedbacktoken.Key{{KID: "k1", Secret: "feedback-secret-feedback-secret!"}},
		})
		require.NoError(t, err)
	}
	f.grants, err = relaygrant.NewSigner(relaygrant.Keys{ActiveKID: "g1", Keys: map[string][]byte{"g1": []byte("relay-grant-secret-relay-grant-s")}})
	require.NoError(t, err)
	cfg.RelayGrants = f.grants
	f.signer, err = accept.NewMailSigner(cfg)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, []byte(signMessage), 0o600))
	f.msg = accept.Message{TenantID: f.tenantID, MessageID: uuid.New(), AcceptedAt: time.Now().UTC(), Path: path}
	return f
}

func (f *signFixture) task(policy corbiev1.SmtpSigningPolicy, stream corbiev1.MailStreamType) *corbiev1.SmtpEgressTask {
	return &corbiev1.SmtpEgressTask{
		Metadata: &corbiev1.EgressMetadata{
			TenantId: f.tenantID.String(), ListenerId: uuid.New().String(), TaskId: uuid.New().String(),
			MailStreamType: stream,
		},
		Payload: &corbiev1.Payload{Envelope: &corbiev1.Envelope{
			MailFrom: "sender@example.test",
			RcptTo:   []*corbiev1.Recipient{{Address: "user@remote.test"}},
		}},
		SigningPolicy: policy,
		ArcSealContext: &corbiev1.ArcSealContext{
			AuthenticationResults: "mx.example.test; spf=pass smtp.mailfrom=example.test",
			ChainValidation:       corbiev1.ArcChainValidationStatus_ARC_CHAIN_VALIDATION_STATUS_NONE,
		},
	}
}

func (f *signFixture) sign(t *testing.T, task *corbiev1.SmtpEgressTask) {
	t.Helper()
	require.NoError(t, f.signer.Sign(t.Context(), f.msg, &accept.Task{Message: task}))
}

// verify checks the DKIM signatures of the message as delivered: the header block, then the object.
func (f *signFixture) verify(t *testing.T, task *corbiev1.SmtpEgressTask, record string) []dkim.Result {
	t.Helper()
	der, err := x509.MarshalPKIXPublicKey(&f.key.PublicKey)
	require.NoError(t, err)
	resolver := ravendns.MockResolver{TXT: map[string][]string{
		record: {"v=DKIM1; k=rsa; p=" + base64.StdEncoding.EncodeToString(der)},
	}}
	stored, err := os.ReadFile(f.msg.Path)
	require.NoError(t, err)
	delivered := append(append([]byte(nil), task.GetHeaderBlock()...), stored...)
	results, err := (&dkim.Verifier{Resolver: resolver}).Verify(t.Context(), delivered)
	require.NoError(t, err)
	return results
}

func TestMailSignerSignsTheFeedbackHeadersItAdds(t *testing.T) {
	f := newSignFixture(t, true)
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, corbiev1.MailStreamType_MAIL_STREAM_TYPE_MARKETING)

	f.sign(t, task)

	block := string(task.GetHeaderBlock())
	require.True(t, strings.HasPrefix(block, "DKIM-Signature:"), block)
	assert.Contains(t, block, "\r\nList-Unsubscribe: <https://feedback.example.test/v1/feedback/unsubscribe/")
	assert.Contains(t, block, "\r\nList-Unsubscribe-Post: List-Unsubscribe=One-Click\r\n")
	assert.Contains(t, block, "\r\nX-Corbie-Feedback-ID: ")
	results := f.verify(t, task, "s1._domainkey.example.test.")
	require.Len(t, results, 1)
	assert.Equal(t, dkim.StatusPass, results[0].Status, results[0].Err)
	signed := strings.ToLower(strings.Join(results[0].Signature.SignedHeaders, ":"))
	for _, name := range []string{"list-unsubscribe", "list-unsubscribe-post", "x-corbie-feedback-id"} {
		assert.Contains(t, ":"+signed+":", ":"+name+":")
	}

	require.Len(t, f.store.feedback, 1)
	ref := f.store.feedback[0]
	assert.Equal(t, ref.BounceAddress, task.GetPayload().GetEnvelope().GetMailFrom())
	assert.Equal(t, "user@remote.test", ref.Recipient)
	assert.Equal(t, f.msg.AcceptedAt.Add(180*24*time.Hour), ref.ExpiresAt)
	assert.True(t, strings.HasPrefix(task.GetPayload().GetEnvelope().GetDsn().GetEnvid(), "corbie."))
}

func TestMailSignerLeavesAnUnverifiedSenderWithoutAToken(t *testing.T) {
	f := newSignFixture(t, true)
	unverified := "pending"
	domain := f.store.domains["example.test"]
	domain.Status = &unverified
	f.store.domains["example.test"] = domain
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL)

	f.sign(t, task)

	assert.NotContains(t, string(task.GetHeaderBlock()), "Feedback-ID")
	assert.Equal(t, "sender@example.test", task.GetPayload().GetEnvelope().GetMailFrom())
	assert.Empty(t, f.store.feedback)
}

func TestMailSignerFailsATaskWhoseSendingDomainLookupFails(t *testing.T) {
	f := newSignFixture(t, true)
	outage := errors.New("connection refused")
	f.store.domainErr = outage
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, corbiev1.MailStreamType_MAIL_STREAM_TYPE_MARKETING)

	err := f.signer.Sign(t.Context(), f.msg, &accept.Task{Message: task})

	require.ErrorIs(t, err, outage)
	require.ErrorContains(t, err, f.tenantID.String())
	require.ErrorContains(t, err, `"example.test"`)
	assert.Empty(t, task.GetHeaderBlock())
	assert.Equal(t, "sender@example.test", task.GetPayload().GetEnvelope().GetMailFrom())
	assert.Empty(t, f.store.feedback)
	assert.False(t, f.keys.called)
}

func TestMailSignerRefusesAnInboundOnlyDomainBeforeLoadingKeys(t *testing.T) {
	f := newSignFixture(t, false)
	domain := f.store.domains["example.test"]
	domain.SendingEnabled = false
	f.store.domains["example.test"] = domain
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL)

	err := f.signer.Sign(t.Context(), f.msg, &accept.Task{Message: task})

	require.ErrorContains(t, err, "not enabled for outbound sending")
	assert.False(t, f.keys.called)
}

func TestMailSignerSignsANullReversePathWithItsExplicitDomain(t *testing.T) {
	f := newSignFixture(t, false)
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL)
	task.Payload.Envelope.MailFrom = "<>"
	task.StandardSigningDomain = "Example.Test."

	f.sign(t, task)

	results := f.verify(t, task, "s1._domainkey.example.test.")
	require.Len(t, results, 1)
	assert.Equal(t, dkim.StatusPass, results[0].Status, results[0].Err)
}

func TestMailSignerSealsAndRewritesForwardedMail(t *testing.T) {
	f := newSignFixture(t, true)
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_FORWARD, corbiev1.MailStreamType_MAIL_STREAM_TYPE_MARKETING)

	f.sign(t, task)

	block := string(task.GetHeaderBlock())
	assert.True(t, strings.HasPrefix(block, "ARC-Seal:"), block)
	assert.Contains(t, block, "d=forward.example.test")
	assert.Contains(t, block, "s=arc1")
	assert.NotContains(t, block, "List-Unsubscribe")
	assert.NotContains(t, block, "Feedback-ID")
	mailFrom := task.GetPayload().GetEnvelope().GetMailFrom()
	assert.True(t, strings.HasPrefix(mailFrom, "SRS0="), mailFrom)
	require.Len(t, f.store.srsRefs, 1)
	assert.Equal(t, "sender@example.test", f.store.srsRefs[0].OriginalMailFrom)
	assert.Equal(t, mailFrom, f.store.srsRefs[0].SrsAddress)
	assert.Empty(t, f.store.feedback)
}

func TestMailSignerSignsPlatformDSNsWithThePlatformIdentity(t *testing.T) {
	f := newSignFixture(t, true)
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PLATFORM_DSN, corbiev1.MailStreamType_MAIL_STREAM_TYPE_SYSTEM)
	task.Payload.Envelope.MailFrom = "<>"

	f.sign(t, task)

	results := f.verify(t, task, "dsn1._domainkey.forward.example.test.")
	require.Len(t, results, 1)
	assert.Equal(t, dkim.StatusPass, results[0].Status, results[0].Err)
	assert.False(t, f.keys.called)
	assert.Empty(t, f.store.feedback)
}

func TestMailSignerAddsNoSignatureToPassthroughMail(t *testing.T) {
	f := newSignFixture(t, false)
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH, corbiev1.MailStreamType_MAIL_STREAM_TYPE_SYSTEM)

	f.sign(t, task)

	assert.Empty(t, task.GetHeaderBlock())
	assert.Equal(t, "sender@example.test", task.GetPayload().GetEnvelope().GetMailFrom())
}

func TestMailSignerLeavesOtherTasksAlone(t *testing.T) {
	f := newSignFixture(t, true)
	task := &corbiev1.S3EgressTask{Metadata: &corbiev1.EgressMetadata{TenantId: f.tenantID.String()}, Payload: &corbiev1.Payload{}}

	require.NoError(t, f.signer.Sign(t.Context(), f.msg, &accept.Task{Message: task}))

	assert.Empty(t, task.GetHeaderBlock())
	assert.Empty(t, f.store.feedback)
}

func TestMailSignerGrantsARelayTaskItsCredentialsUntilItsDeadline(t *testing.T) {
	f := newSignFixture(t, false)
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH, corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL)
	task.Metadata.AcceptedAtUtc = f.msg.AcceptedAt.Unix()
	task.DeliveryTarget = &corbiev1.SmtpDeliveryTarget{Target: &corbiev1.SmtpDeliveryTarget_SmarthostRelay{
		SmarthostRelay: &corbiev1.SmarthostRelayDelivery{RelayRef: "relay-primary"}}}

	f.sign(t, task)

	grant, err := f.grants.Verify(task.GetDeliveryTarget().GetSmarthostRelay().GetGrant(), f.msg.AcceptedAt)
	require.NoError(t, err)
	assert.Equal(t, relaygrant.Grant{
		TenantID: f.tenantID, RelayRef: "relay-primary", TaskID: task.GetMetadata().GetTaskId(),
		Expires: time.Unix(task.GetMetadata().GetAcceptedAtUtc(), 0).Add(24 * time.Hour).UTC(),
	}, grant)
}

func TestMailSignerGrantsNothingToADirectTask(t *testing.T) {
	f := newSignFixture(t, false)
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH, corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL)
	task.DeliveryTarget = &corbiev1.SmtpDeliveryTarget{Target: &corbiev1.SmtpDeliveryTarget_DirectMx{DirectMx: &corbiev1.DirectMxDelivery{}}}

	f.sign(t, task)

	assert.Nil(t, task.GetDeliveryTarget().GetSmarthostRelay())
}

func TestMailSignerRefusesARelayWithoutGrants(t *testing.T) {
	f := newSignFixture(t, false)
	rewriter, err := srs.New("forward.example.test", []byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	signer, err := accept.NewMailSigner(accept.SignerConfig{Store: f.store, Keys: f.keys, SRS: rewriter,
		Forwarding: config.SMTPForwarding{
			Domain: "forward.example.test",
			ARC:    config.SMTPForwardingARC{Selector: "arc1", AuthServID: "mx.example.test", PrivateKey: f.keys.pem},
			DSN:    config.SMTPForwardingDSN{Selector: "dsn1", PrivateKey: f.keys.pem},
		}})
	require.NoError(t, err)
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_PASSTHROUGH, corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL)
	task.Metadata.AcceptedAtUtc = f.msg.AcceptedAt.Unix()
	task.DeliveryTarget = &corbiev1.SmtpDeliveryTarget{Target: &corbiev1.SmtpDeliveryTarget_SmarthostRelay{
		SmarthostRelay: &corbiev1.SmarthostRelayDelivery{RelayRef: "relay-primary"}}}

	require.ErrorContains(t, signer.Sign(t.Context(), f.msg, &accept.Task{Message: task}), "relay grants")
}

func TestMailSignerRefusesAMessageWithoutAHeaderSection(t *testing.T) {
	f := newSignFixture(t, false)
	require.NoError(t, os.WriteFile(f.msg.Path, bytes.Repeat([]byte("x"), 64), 0o600))
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL)

	err := f.signer.Sign(t.Context(), f.msg, &accept.Task{Message: task})

	require.ErrorContains(t, err, "read message headers")
}

func TestMailSignerKeepsAndSignsTheHeadersTheServiceSet(t *testing.T) {
	f := newSignFixture(t, true)
	require.NoError(t, os.WriteFile(f.msg.Path, []byte(sharedMessage), 0o600))
	task := f.task(corbiev1.SmtpSigningPolicy_SMTP_SIGNING_POLICY_STANDARD, corbiev1.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL)
	task.HeaderBlock = []byte("Message-ID: <recipient-a@example.test>\r\n")

	f.sign(t, task)

	block := string(task.GetHeaderBlock())
	assert.True(t, strings.HasSuffix(block, "\r\nMessage-ID: <recipient-a@example.test>\r\n"), block)
	results := f.verify(t, task, "s1._domainkey.example.test.")
	require.Len(t, results, 1)
	assert.Equal(t, dkim.StatusPass, results[0].Status, results[0].Err)
	assert.Contains(t, strings.ToLower(strings.Join(results[0].Signature.SignedHeaders, ":")), "message-id")
	require.Len(t, f.store.feedback, 1)
	assert.Equal(t, "<recipient-a@example.test>", *f.store.feedback[0].MessageRef)
}
