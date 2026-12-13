// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package cli

import (
	"context"
	"errors"
	"testing"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/accept"
	events "corbie.sh/api/proto/gen/corbie/v1"
	db "corbie.sh/store/postgres/gen"
)

type fakeSuppressionQueries struct {
	rows []db.ListSuppressedRecipientsRow
	err  error
}

func (f fakeSuppressionQueries) ListSuppressedRecipients(context.Context, db.ListSuppressedRecipientsParams) ([]db.ListSuppressedRecipientsRow, error) {
	return f.rows, f.err
}

func TestSuppressionLookupPrefersGlobalAndMapsScopes(t *testing.T) {
	t.Parallel()
	bounce, complaint := "bounce", "spam_complaint"
	got, err := suppressionLookup{queries: fakeSuppressionQueries{rows: []db.ListSuppressedRecipientsRow{
		{CanonicalEmailAddress: "same@example.net", Reason: &bounce, FeedbackCount: 2, Scope: "tenant"},
		{CanonicalEmailAddress: "same@example.net", Reason: &complaint, FeedbackCount: 1, Scope: "global"},
		{CanonicalEmailAddress: "tenant@example.net", Scope: "tenant"},
		{CanonicalEmailAddress: "ignored@example.net", Scope: "other"},
	}}}.SuppressedRecipients(t.Context(), uuid.New(), []string{"same@example.net", "tenant@example.net", "ignored@example.net"})
	require.NoError(t, err)

	assert.Equal(t, accept.Suppression{
		Cause: events.SuppressionCause_SUPPRESSION_CAUSE_GLOBAL_LIST, Scope: "global",
		Reason: "spam_complaint", FeedbackCount: 1,
	}, got["same@example.net"])
	assert.Equal(t, accept.Suppression{
		Cause: events.SuppressionCause_SUPPRESSION_CAUSE_TENANT_LIST, Scope: "tenant",
	}, got["tenant@example.net"])
	assert.NotContains(t, got, "ignored@example.net")
}

func TestSuppressionLookupReportsAQueryFailure(t *testing.T) {
	t.Parallel()
	_, err := suppressionLookup{queries: fakeSuppressionQueries{err: errors.New("database unavailable")}}.
		SuppressedRecipients(t.Context(), uuid.New(), []string{"r@example.net"})
	require.ErrorContains(t, err, "list suppressed recipients")
}
