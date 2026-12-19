// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"bytes"
	"context"
	"testing"

	"uuid"

	"github.com/stretchr/testify/require"
	"github.com/synqronlabs/raven/mail"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	mailledger "corbie.sh/ledger"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil/spooltest"
)

// noopSigner adds nothing to a task's header block: these tests are about what submission builds,
// and accept's own tests cover signing.
type noopSigner struct{}

func (noopSigner) Sign(context.Context, accept.Message, *accept.Task) error { return nil }

// bounceSigner points each task's reverse path at a bounce address, as the feedback signer does
// for a sender with a verified sending domain.
type bounceSigner struct{ address string }

func (s bounceSigner) Sign(_ context.Context, _ accept.Message, task *accept.Task) error {
	if smtp, ok := task.Message.(*events.SmtpEgressTask); ok {
		smtp.GetPayload().GetEnvelope().MailFrom = s.address
	}
	return nil
}

// noSuppression finds no suppressed recipients: these tests are about what submission builds.
type noSuppression struct{}

func (noSuppression) SuppressedRecipients(context.Context, uuid.UUID, []string) (map[string]accept.Suppression, error) {
	return nil, nil
}

// sharedPoolsOnly chooses among the shared pools the querier lists, for a workspace without leases.
type sharedPoolsOnly struct {
	pools ipPoolQuerier
}

func (sharedPoolsOnly) ListLeasedIPPoolsForStreamType(context.Context, db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error) {
	return nil, nil
}

func (p sharedPoolsOnly) ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	return p.pools.ListIPPoolsByStreamType(ctx, streamType)
}

// testEgressPublisher returns an egress publisher that accepts into an in-memory spool, and the
// spool.
func testEgressPublisher(t *testing.T, pub publisher, pools ipPoolQuerier) (*egressTaskPublisher, *spooltest.Spool) {
	t.Helper()
	return testEgressPublisherWithSigner(t, pub, pools, noopSigner{})
}

// testEgressPublisherWithSigner is testEgressPublisher with signer in the accept path.
func testEgressPublisherWithSigner(t *testing.T, pub publisher, pools ipPoolQuerier, signer accept.Signer) (*egressTaskPublisher, *spooltest.Spool) {
	t.Helper()
	stored := &spooltest.Spool{}
	acceptor, err := accept.New(mailledger.SourceSMTPSubmission, stored, pub, sharedPoolsOnly{pools}, signer, noSuppression{})
	require.NoError(t, err)
	return newEgressTaskPublisher(pub, pools, acceptor), stored
}

// storedMessageParts returns the message as a published task's recipient gets it: the task's own
// headers, then the stored copy.
func storedMessageParts(t *testing.T, stored *spooltest.Spool, task *events.SmtpEgressTask) (mail.Headers, []byte) {
	t.Helper()
	data, ok := stored.Get(task.GetPayload().GetSpoolKey())
	require.True(t, ok, "the task names a stored copy")
	rendered := append(append([]byte(nil), task.GetHeaderBlock()...), data...)
	headerBlock, body, ok := bytes.Cut(rendered, []byte("\r\n\r\n"))
	require.True(t, ok)
	headers := mail.ParseHeaders(headerBlock)
	require.NoError(t, headers.Validate())
	return headers, append([]byte(nil), body...)
}
