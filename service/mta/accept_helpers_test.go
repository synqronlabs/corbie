package mta

import (
	"context"
	"crypto/sha256"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	mailledger "corbie.sh/ledger"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
)

// memSpool keeps accepted messages in memory.
type memSpool struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (m *memSpool) PutFile(_ context.Context, key, path string) (spool.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return spool.Object{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.objects == nil {
		m.objects = make(map[string][]byte)
	}
	m.objects[key] = data
	digest := sha256.Sum256(data)
	return spool.Object{Key: key, Size: int64(len(data)), SHA256: digest[:]}, nil
}

func (m *memSpool) get(key string) ([]byte, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	data, ok := m.objects[key]
	return data, ok
}

func (m *memSpool) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.objects)
}

// noopSigner leaves header blocks empty: these tests are about what mta builds, and accept's own
// tests cover signing.
type noopSigner struct{}

func (noopSigner) Sign(context.Context, accept.Message, *accept.Task) error { return nil }

// sharedPoolsOnly chooses among the shared pools the routes list, for a workspace without leases.
type sharedPoolsOnly struct {
	routes inboundRouteResolver
}

func (sharedPoolsOnly) ListLeasedIPPoolsForStreamType(context.Context, db.ListLeasedIPPoolsForStreamTypeParams) ([]db.ListLeasedIPPoolsForStreamTypeRow, error) {
	return nil, nil
}

func (p sharedPoolsOnly) ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.IpPool, error) {
	return p.routes.ListIPPoolsByStreamType(ctx, streamType)
}

// sessionAcceptor accepts through the session's publisher and routes as they are when DATA runs,
// because tests replace them after building the session.
type sessionAcceptor struct {
	sess  *session
	spool *memSpool
}

func (a *sessionAcceptor) Accept(ctx context.Context, msg accept.Message, tasks []*accept.Task) (spool.Object, error) {
	acceptor, err := accept.New(mailledger.SourceSMTPMTA, a.spool, a.sess.publisher, sharedPoolsOnly{a.sess.routes}, noopSigner{})
	if err != nil {
		return spool.Object{}, err
	}
	return acceptor.Accept(ctx, msg, tasks)
}

func (a *sessionAcceptor) Prepare(ctx context.Context, msg accept.Message, tasks []*accept.Task) (*accept.Prepared, error) {
	acceptor, err := accept.New(mailledger.SourceSMTPMTA, a.spool, a.sess.publisher, sharedPoolsOnly{a.sess.routes}, noopSigner{})
	if err != nil {
		return nil, err
	}
	return acceptor.Prepare(ctx, msg, tasks)
}

// useTestAcceptor gives sess an acceptor over an in-memory spool.
func useTestAcceptor(sess *session) {
	sess.acceptor = &sessionAcceptor{sess: sess, spool: &memSpool{}}
}

// storedMessage returns the stored object a published task's payload names.
func storedMessage(tb testing.TB, sess *session, payload *events.Payload) ([]byte, error) {
	tb.Helper()
	acceptor, ok := sess.acceptor.(*sessionAcceptor)
	require.True(tb, ok, "session has no test acceptor")
	data, found := acceptor.spool.get(payload.GetSpoolKey())
	if !found {
		return nil, os.ErrNotExist
	}
	return data, nil
}

func storedMessageCount(tb testing.TB, sess *session) int {
	tb.Helper()
	acceptor, ok := sess.acceptor.(*sessionAcceptor)
	require.True(tb, ok, "session has no test acceptor")
	return acceptor.spool.count()
}
