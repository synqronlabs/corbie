// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"os"
	"testing"

	"uuid"

	"github.com/stretchr/testify/require"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/bus"
	mailledger "corbie.sh/ledger"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/testutil/spooltest"
)

// noopSigner leaves header blocks empty: these tests are about what mta builds, and accept's own
// tests cover signing.
type noopSigner struct{}

func (noopSigner) Sign(context.Context, accept.Message, *accept.Task) error { return nil }

// noSuppression finds no suppressed recipients: these tests are about what mta builds.
type noSuppression struct{}

func (noSuppression) SuppressedRecipients(context.Context, uuid.UUID, []string) (map[string]accept.Suppression, error) {
	return nil, nil
}

// sharedPoolsOnly chooses among the shared pools the routes list, for a workspace without leases.
type sharedPoolsOnly struct {
	routes inboundRouteResolver
}

func (sharedPoolsOnly) ListLeasedIPPoolsForStreamType(context.Context, db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error) {
	return nil, nil
}

// testRelayPoolID is the relay pool every relay without a dedicated pool goes to in these tests.
var testRelayPoolID = uuid.MustParse("00000000-0000-4000-8000-0000000c0a11")

// testRelayPoolSubject is the relay pool's subject.
var testRelayPoolSubject = bus.PoolSubject(testRelayPoolID)

func (p sharedPoolsOnly) ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error) {
	if streamType == "relay" {
		pool := db.IpPool{ID: testRelayPoolID, Name: "relay", StreamType: "relay", Status: "active", Weight: 1}
		return []db.ListIPPoolsByStreamTypeRow{{IpPool: pool, EffectiveWeight: 1}}, nil
	}
	return p.routes.ListIPPoolsByStreamType(ctx, streamType)
}

// sessionAcceptor accepts through the session's publisher and routes as they are when DATA runs,
// because tests replace them after building the session.
type sessionAcceptor struct {
	sess  *session
	spool *spooltest.Spool
}

func (a *sessionAcceptor) Accept(ctx context.Context, msg accept.Message, tasks []*accept.Task) (accept.Result, error) {
	acceptor, err := accept.New(mailledger.SourceSMTPMTA, a.spool, a.sess.publisher, sharedPoolsOnly{a.sess.routes}, noopSigner{}, noSuppression{})
	if err != nil {
		return accept.Result{}, err
	}
	return acceptor.Accept(ctx, msg, tasks)
}

func (a *sessionAcceptor) Prepare(ctx context.Context, msg accept.Message, tasks []*accept.Task) (*accept.Prepared, error) {
	acceptor, err := accept.New(mailledger.SourceSMTPMTA, a.spool, a.sess.publisher, sharedPoolsOnly{a.sess.routes}, noopSigner{}, noSuppression{})
	if err != nil {
		return nil, err
	}
	return acceptor.Prepare(ctx, msg, tasks)
}

// useTestAcceptor gives sess an acceptor over an in-memory spool.
func useTestAcceptor(sess *session) {
	sess.acceptor = &sessionAcceptor{sess: sess, spool: &spooltest.Spool{}}
}

// storedMessage returns the stored object a published task's payload names.
func storedMessage(tb testing.TB, sess *session, payload *events.Payload) ([]byte, error) {
	tb.Helper()
	acceptor, ok := sess.acceptor.(*sessionAcceptor)
	require.True(tb, ok, "session has no test acceptor")
	data, found := acceptor.spool.Get(payload.GetSpoolKey())
	if !found {
		return nil, os.ErrNotExist
	}
	return data, nil
}

func storedMessageCount(tb testing.TB, sess *session) int {
	tb.Helper()
	acceptor, ok := sess.acceptor.(*sessionAcceptor)
	require.True(tb, ok, "session has no test acceptor")
	return acceptor.spool.Len()
}
