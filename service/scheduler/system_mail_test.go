// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	ravenclient "github.com/synqronlabs/raven/client"

	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/postgres/gen/mocks"
	"corbie.sh/systemmail"
)

// recordingTransport captures deliveries and returns a fixed error.
type recordingTransport struct {
	deliveries []systemmail.Delivery
	err        error
}

func (t *recordingTransport) Deliver(_ context.Context, delivery systemmail.Delivery) error {
	t.deliveries = append(t.deliveries, delivery)
	return t.err
}

func systemMailTestService(t *testing.T, transport systemmail.Transport) (*Service, *mocks.MockQuerier) {
	t.Helper()
	queries := mocks.NewMockQuerier(t)
	return New(slog.New(slog.DiscardHandler), Options{
		Queries: queries,
		PlatformMail: PlatformMailSettings{
			Enabled:             true,
			Transport:           transport,
			FromAddress:         "notify@example.test",
			ReplyToAddress:      "replies@example.test",
			SupportAddress:      "support@example.test",
			SiteBaseURL:         "https://site.example.test",
			DashboardBaseURL:    "https://app.example.test",
			ConfirmationBaseURL: "https://app.example.test/verify-forwarding-destination",
		},
	}), queries
}

func systemMailTestJob(t *testing.T, attempts int32) db.SystemMailJob {
	t.Helper()
	payload, err := json.Marshal(systemmail.InvitePayload{
		InviteID:      uuid.MustParse("01a15880-4788-70da-ab78-5abaad044570"),
		WorkspaceSlug: "atlas",
		Role:          "operator",
		ExpiresAt:     time.Now().UTC().Add(7 * 24 * time.Hour),
	})
	require.NoError(t, err)
	return db.SystemMailJob{
		ID:           uuid.MustParse("01a15880-4788-70da-ab78-5abaad04457d"),
		Kind:         string(systemmail.KindWorkspaceInvite),
		DedupeKey:    "workspace_invite:01a15880-4788-70da-ab78-5abaad044570",
		TenantID:     ptr(uuid.MustParse("01a15880-4788-70da-ab78-5abaad044571")),
		Recipient:    "invitee@example.test",
		Payload:      payload,
		Status:       "sending",
		AttemptCount: attempts,
		MaxAttempts:  systemMailMaxAttempts,
	}
}

// expectSystemMailLeaseRenewal registers the ownership re-check that precedes
// every delivery.
func expectSystemMailLeaseRenewal(queries *mocks.MockQuerier) {
	queries.EXPECT().RenewSystemMailJobLease(mock.Anything, mock.Anything).Return(uuid.Nil(), nil).Once()
}

func ptr[T any](v T) *T { return &v }

func TestSystemMailQueueSendsAndCompletes(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)

	var storedTokenHash []byte
	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, params db.SetSystemMailJobTokenParams) (db.SystemMailJob, error) {
			storedTokenHash = params.TokenHash
			return job, nil
		}).Once()
	expectSystemMailLeaseRenewal(queries)
	queries.EXPECT().CompleteSystemMailJob(mock.Anything, db.CompleteSystemMailJobParams{ID: job.ID, AttemptCount: 1}).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))

	require.Len(t, transport.deliveries, 1)
	delivery := transport.deliveries[0]
	require.Equal(t, job.ID.String(), delivery.JobID)
	require.Equal(t, job.Kind, delivery.Kind)
	require.Equal(t, "invitee@example.test", delivery.Recipient)
	require.Contains(t, delivery.Subject, "atlas")
	require.Contains(t, delivery.HTML, `lang="en"`)
	require.Contains(t, delivery.Text, "Accept the invitation")
	// The message carries an invite token, and only its hash is persisted.
	require.Contains(t, delivery.Text, "#token=")
	require.NotEmpty(t, storedTokenHash)
	require.Len(t, storedTokenHash, 32)
}

func TestSystemMailQueueRetriesTransientFailure(t *testing.T) {
	transport := &recordingTransport{err: &ravenclient.SMTPError{Code: 451, Message: "try later"}}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).Return(job, nil).Once()
	expectSystemMailLeaseRenewal(queries)
	queries.EXPECT().RetrySystemMailJob(mock.Anything, mock.MatchedBy(func(params db.RetrySystemMailJobParams) bool {
		return params.ID == job.ID && params.AttemptCount == 1 &&
			params.LastErrorCategory != nil && *params.LastErrorCategory == "smtp_transient" &&
			params.AvailableAt.After(time.Now())
	})).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))
}

func TestSystemMailQueueFailsPermanentFailureWithoutRetry(t *testing.T) {
	transport := &recordingTransport{err: &ravenclient.SMTPError{Code: 550, Message: "no such user"}}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).Return(job, nil).Once()
	expectSystemMailLeaseRenewal(queries)
	queries.EXPECT().FailSystemMailJob(mock.Anything, mock.MatchedBy(func(params db.FailSystemMailJobParams) bool {
		return params.ID == job.ID && params.LastErrorCategory != nil && *params.LastErrorCategory == "smtp_permanent"
	})).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))
}

func TestSystemMailQueueStopsAtMaxAttempts(t *testing.T) {
	transport := &recordingTransport{err: &ravenclient.SMTPError{Code: 451, Message: "try later"}}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, systemMailMaxAttempts)

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).Return(job, nil).Once()
	expectSystemMailLeaseRenewal(queries)
	queries.EXPECT().FailSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))
}

func TestSystemMailQueueFailsUnsupportedKind(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)
	job.Kind = "a_kind_with_no_renderer"

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().FailSystemMailJob(mock.Anything, mock.MatchedBy(func(params db.FailSystemMailJobParams) bool {
		return params.LastErrorCategory != nil && *params.LastErrorCategory == "unsupported_kind"
	})).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))
	require.Empty(t, transport.deliveries, "a kind with no renderer must never be delivered")
}

// TestSystemMailKindsRegisterEveryKind keeps the producers and the worker in
// step. Every kind the catalog can render can be queued by some producer, but a
// kind the worker does not register fails terminally on its first attempt,
// which is how the workspace welcome notice stopped being delivered.
func TestSystemMailKindsRegisterEveryKind(t *testing.T) {
	catalog := systemmail.NewCatalog()
	kinds := catalog.Kinds()
	require.Len(t, systemMailKinds, len(kinds), "every documented kind has exactly one renderer")
	for _, kind := range kinds {
		registered, ok := systemMailKinds[kind]
		require.True(t, ok, "system mail kind %q has no registered renderer", kind)
		require.NotNil(t, registered.render, "system mail kind %q has no render function", kind)
	}
}

// TestSystemMailStoredKindsRenderEnvelope proves each kind that queues its own
// message struct decodes that payload and renders it. A registration that names
// the wrong message type fails here instead of in the queue, where it would be a
// terminal failure nobody sees.
func TestSystemMailStoredKindsRenderEnvelope(t *testing.T) {
	payload, err := json.Marshal(systemmail.Base{
		SupportEmail: "support@example.test",
		SiteURL:      "https://site.example.test",
		DashboardURL: "https://app.example.test",
	})
	require.NoError(t, err)
	special := map[systemmail.Kind]bool{
		systemmail.KindWorkspaceInvite:                         true,
		systemmail.KindForwardingDestinationVerification:       true,
		systemmail.KindForwardingDestinationVerificationFailed: true,
	}
	service, _ := systemMailTestService(t, &recordingTransport{})
	for kind, registration := range systemMailKinds {
		if special[kind] {
			continue
		}
		message, renderErr := registration.render(service, db.SystemMailJob{Kind: string(kind), Payload: payload}, "")
		require.NoError(t, renderErr, "kind %q does not render its own message struct", kind)
		require.NotEmpty(t, message.Subject, "kind %q rendered no subject", kind)
		require.NotEmpty(t, message.Text, "kind %q rendered no text body", kind)
	}
}

func TestSystemMailQueueSendsWorkspaceWelcome(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)
	job.Kind = string(systemmail.KindWorkspaceWelcome)
	payload, err := json.Marshal(systemmail.WorkspaceWelcomeMessage{
		Base: systemmail.Base{
			SupportEmail: "support@example.test",
			SiteURL:      "https://site.example.test",
			DashboardURL: "https://app.example.test/workspaces/atlas",
			Status:       systemmail.Status{Label: "Workspace ready", Tone: "positive"},
			CTA:          systemmail.CTA{Label: "Open your workspace", URL: "https://app.example.test/workspaces/atlas"},
		},
		WorkspaceName: "atlas",
	})
	require.NoError(t, err)
	job.Payload = payload

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	expectSystemMailLeaseRenewal(queries)
	queries.EXPECT().CompleteSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))

	require.Len(t, transport.deliveries, 1)
	require.Equal(t, string(systemmail.KindWorkspaceWelcome), transport.deliveries[0].Kind)
	require.Contains(t, transport.deliveries[0].Text, "atlas")
}

// TestSystemMailQueueClaimsWhileTenantSuspended proves the queue has no
// tenant-status gate. The mock has no expectation for any tenant-state lookup,
// so an unexpected call would fail the test, and the delivery must still happen.
func TestSystemMailQueueClaimsWhileTenantSuspended(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).Return(job, nil).Once()
	expectSystemMailLeaseRenewal(queries)
	queries.EXPECT().CompleteSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))
	require.Len(t, transport.deliveries, 1)
}

func TestSystemMailQueueReclaimsStaleLease(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)

	var staleBefore time.Time
	before := time.Now()
	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, arg pgtype.Timestamptz) (db.SystemMailJob, error) {
			require.True(t, arg.Valid, "the claim must pass a bounded lease window")
			staleBefore = arg.Time
			return job, nil
		}).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).Return(job, nil).Once()
	expectSystemMailLeaseRenewal(queries)
	queries.EXPECT().CompleteSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))

	// A job stuck in "sending" longer than the lease is reclaimable.
	require.WithinDuration(t, before.Add(-systemMailLease), staleBefore, 5*time.Second)
}

func TestSystemMailQueueStopsWhenLeaseIsLostBeforeDelivery(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().RenewSystemMailJobLease(mock.Anything, mock.Anything).Return(uuid.Nil(), pgx.ErrNoRows).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))
	require.Empty(t, transport.deliveries, "a job reclaimed by another worker must not be delivered twice")
}

func TestSystemMailQueueRetriesWhenTokenStoreFails(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).Return(db.SystemMailJob{}, errors.New("database is unavailable")).Once()
	queries.EXPECT().RetrySystemMailJob(mock.Anything, mock.MatchedBy(func(params db.RetrySystemMailJobParams) bool {
		return params.LastErrorCategory != nil && *params.LastErrorCategory == "token_store"
	})).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))
	require.Empty(t, transport.deliveries)
}

func TestSystemMailQueueIdlesWhenNothingIsQueued(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(db.SystemMailJob{}, pgx.ErrNoRows).Once()

	require.False(t, service.processNextSystemMailJob(context.Background()))
	require.Empty(t, transport.deliveries)
}

func TestSystemMailQueueStopsWhenLeaseIsLostBeforeSend(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).Return(db.SystemMailJob{}, pgx.ErrNoRows).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))
	require.Empty(t, transport.deliveries, "a lost lease must not send")
}

// TestSystemMailQueueFailsAnExpiredInvite covers a job that outlived its invite:
// the link would be dead on arrival, so the message is not sent at all.
func TestSystemMailQueueFailsAnExpiredInvite(t *testing.T) {
	transport := &recordingTransport{}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)
	payload, err := json.Marshal(systemmail.InvitePayload{
		InviteID:      uuid.MustParse("01a15880-4788-70da-ab78-5abaad044570"),
		WorkspaceSlug: "atlas",
		Role:          "operator",
		ExpiresAt:     time.Now().UTC().Add(-time.Minute),
	})
	require.NoError(t, err)
	job.Payload = payload

	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().FailSystemMailJob(mock.Anything, mock.MatchedBy(func(params db.FailSystemMailJobParams) bool {
		return params.LastErrorCategory != nil && *params.LastErrorCategory == "token_expired"
	})).Return(job, nil).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))
	require.Empty(t, transport.deliveries, "an expired link must not be mailed")
}

func TestSystemMailRetryDelayGrowsAndIsBounded(t *testing.T) {
	id := uuid.MustParse("01a15880-4788-70da-ab78-5abaad04457d")
	first := systemMailRetryDelay(1, id)
	second := systemMailRetryDelay(2, id)
	require.GreaterOrEqual(t, second, first)
	require.LessOrEqual(t, systemMailRetryDelay(30, id), time.Hour+15*time.Minute)
	require.GreaterOrEqual(t, first, time.Minute)
}

// TestSystemMailTerminalForwardingFailureNotifiesTheOwner covers the kind that
// reports a destination nobody confirmed: the address never answered, so the
// owners are the only people who can fix it.
func TestSystemMailTerminalForwardingFailureNotifiesTheOwner(t *testing.T) {
	transport := &recordingTransport{err: &ravenclient.SMTPError{Code: 550, Message: "no such user"}}
	service, queries := systemMailTestService(t, transport)
	job := systemMailTestJob(t, 1)
	job.Kind = string(systemmail.KindForwardingDestinationVerification)
	payload, err := json.Marshal(systemmail.ForwardingVerificationPayload{EmailAddress: "ops@partner.example", Reference: "fwd_7Q4X2"})
	require.NoError(t, err)
	job.Payload = payload

	owners := []db.ListActiveWorkspaceOwnerEmailsRow{{UserID: uuid.New(), Email: "owner@example.test"}}
	var notices []db.EnqueueSystemMailJobParams
	queries.EXPECT().ClaimNextSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().SetSystemMailJobToken(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().RenewSystemMailJobLease(mock.Anything, mock.Anything).Return(uuid.Nil(), nil).Once()
	queries.EXPECT().FailSystemMailJob(mock.Anything, mock.Anything).Return(job, nil).Once()
	queries.EXPECT().ListActiveWorkspaceOwnerEmails(mock.Anything, mock.Anything).Return(owners, nil).Once()
	queries.EXPECT().EnqueueSystemMailJob(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, params db.EnqueueSystemMailJobParams) (db.SystemMailJob, error) {
			notices = append(notices, params)
			return db.SystemMailJob{}, nil
		}).Once()

	require.True(t, service.processNextSystemMailJob(context.Background()))

	require.Len(t, notices, 1)
	require.Equal(t, string(systemmail.KindForwardingDestinationVerificationFailed), notices[0].Kind)
	require.Equal(t, "owner@example.test", notices[0].Recipient)
	require.Equal(t, "forwarding_destination_verification_failed:"+job.ID.String()+":owner@example.test", notices[0].DedupeKey)
	var payloadOut map[string]string
	require.NoError(t, json.Unmarshal(notices[0].Payload, &payloadOut))
	require.Equal(t, "ops@partner.example", payloadOut["email_address"])
	require.NotEmpty(t, payloadOut["attempts"])
}
