// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package edge

import (
	"context"
	"testing"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
)

func TestSuppressionLookupCarriesTheReasonAndFeedbackCount(t *testing.T) {
	tenantID := uuid.New()
	recipient := "user@example.test"
	hash := messaging.SuppressionRecipientHash(recipient)
	value, err := proto.Marshal(&events.SuppressedRecipient{
		Reason: "hard_bounce", SuppressedAtUnixMs: 1234, FeedbackCount: 4,
	})
	require.NoError(t, err)
	kv := fakeSuppressionKV{values: map[string][]byte{
		messaging.TenantSuppressionKey(tenantID, hash): value,
	}}

	cause, reason, feedbackCount, err := NewSuppression(kv).Lookup(t.Context(), tenantID, recipient)

	require.NoError(t, err)
	assert.Equal(t, events.SuppressionCause_SUPPRESSION_CAUSE_TENANT_LIST, cause)
	assert.Equal(t, "hard_bounce", reason)
	assert.Equal(t, uint64(4), feedbackCount)
}

func TestSuppressionLookupChecksTheGlobalListFirst(t *testing.T) {
	tenantID := uuid.New()
	recipient := "user@example.test"
	hash := messaging.SuppressionRecipientHash(recipient)
	global, err := proto.Marshal(&events.SuppressedRecipient{Reason: "complaint", FeedbackCount: 2})
	require.NoError(t, err)
	tenant, err := proto.Marshal(&events.SuppressedRecipient{Reason: "hard_bounce", FeedbackCount: 4})
	require.NoError(t, err)
	kv := fakeSuppressionKV{values: map[string][]byte{
		messaging.GlobalSuppressionKey(hash):           global,
		messaging.TenantSuppressionKey(tenantID, hash): tenant,
	}}

	cause, reason, feedbackCount, err := NewSuppression(kv).Lookup(t.Context(), tenantID, recipient)

	require.NoError(t, err)
	assert.Equal(t, events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST, cause)
	assert.Equal(t, "complaint", reason)
	assert.Equal(t, uint64(2), feedbackCount)
}

func TestSuppressionLookupOfAnUnsuppressedRecipientHasNoCount(t *testing.T) {
	cause, reason, feedbackCount, err := NewSuppression(fakeSuppressionKV{}).Lookup(t.Context(), uuid.New(), "user@example.test")

	require.NoError(t, err)
	assert.Equal(t, events.SuppressionCause_SUPPRESSION_CAUSE_UNSPECIFIED, cause)
	assert.Empty(t, reason)
	assert.Zero(t, feedbackCount)
}

// fakeSuppressionKV answers Get from memory; the other bucket operations are never used here.
type fakeSuppressionKV struct {
	jetstream.KeyValue
	values map[string][]byte
}

func (f fakeSuppressionKV) Get(_ context.Context, key string) (jetstream.KeyValueEntry, error) {
	value, ok := f.values[key]
	if !ok {
		return nil, jetstream.ErrKeyNotFound
	}
	return fakeSuppressionEntry{key: key, value: value}, nil
}

type fakeSuppressionEntry struct {
	jetstream.KeyValueEntry
	key   string
	value []byte
}

func (e fakeSuppressionEntry) Key() string   { return e.key }
func (e fakeSuppressionEntry) Value() []byte { return e.value }
