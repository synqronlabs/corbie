// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooksub

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func subscriptionRows(n int) []db.ListWebhookSubscriptionConsumersRow {
	rows := make([]db.ListWebhookSubscriptionConsumersRow, n)
	for i := range rows {
		rows[i] = db.ListWebhookSubscriptionConsumersRow{ID: uuid.New(), TenantID: uuid.New(), ListenerID: uuid.New(), CreatedAt: time.Now()}
	}
	slices.SortFunc(rows, func(a, b db.ListWebhookSubscriptionConsumersRow) int {
		switch {
		case a.ID.String() < b.ID.String():
			return -1
		case a.ID.String() > b.ID.String():
			return 1
		}
		return 0
	})
	return rows
}

// expectPages answers the paged subscription scan from rows, in id order.
func expectPages(q *dbmocks.MockQuerier, rows []db.ListWebhookSubscriptionConsumersRow) {
	q.EXPECT().ListWebhookSubscriptionConsumers(mock.Anything, mock.Anything).RunAndReturn(
		func(_ context.Context, arg db.ListWebhookSubscriptionConsumersParams) ([]db.ListWebhookSubscriptionConsumersRow, error) {
			var page []db.ListWebhookSubscriptionConsumersRow
			for _, row := range rows {
				if row.ID.String() > arg.AfterID.String() && len(page) < int(arg.Limit) {
					page = append(page, row)
				}
			}
			return page, nil
		})
}

func ensuredIDs(consumers *fakeConsumers) []uuid.UUID {
	ids := make([]uuid.UUID, len(consumers.ensured))
	for i, sub := range consumers.ensured {
		ids[i] = sub.ID
	}
	return ids
}

func TestConvergeEnsuresMissingAndOutdatedConsumersAcrossPages(t *testing.T) {
	rows := subscriptionRows(convergePageSize + 2)
	current, outdated := rows[0].ID, rows[convergePageSize].ID
	q := dbmocks.NewMockQuerier(t)
	expectPages(q, rows)
	consumers := &fakeConsumers{existing: map[uuid.UUID]bool{current: true, outdated: false}}

	summary, err := newTestService(t, q, consumers).ConvergeConsumers(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Convergence{Subscriptions: convergePageSize + 2, Ensured: convergePageSize + 1}, summary)
	assert.NotContains(t, ensuredIDs(consumers), current, "a current consumer is left alone")
	assert.Contains(t, ensuredIDs(consumers), outdated, "an outdated consumer is brought up to date")
	assert.Equal(t, rows[1].CreatedAt, consumers.ensured[0].CreatedAt, "a consumer starts at its subscription's creation")
}

func TestConvergeRemovesOnlyTheConsumersOfDeletedSubscriptions(t *testing.T) {
	rows := subscriptionRows(1)
	kept, createdMeanwhile, deleted := rows[0].ID, uuid.New(), uuid.New()
	q := dbmocks.NewMockQuerier(t)
	expectPages(q, rows)
	q.EXPECT().ListExistingWebhookSubscriptionIDs(mock.Anything, mock.MatchedBy(func(ids []uuid.UUID) bool {
		return len(ids) == 2 && slices.Contains(ids, createdMeanwhile) && slices.Contains(ids, deleted)
	})).Return([]uuid.UUID{createdMeanwhile}, nil).Once()
	consumers := &fakeConsumers{existing: map[uuid.UUID]bool{kept: true, createdMeanwhile: true, deleted: true}}

	summary, err := newTestService(t, q, consumers).ConvergeConsumers(t.Context())
	require.NoError(t, err)
	assert.Equal(t, Convergence{Subscriptions: 1, Pruned: 1}, summary)
	assert.Equal(t, []uuid.UUID{deleted}, consumers.removed, "a subscription Postgres still has keeps its consumer")
}

func TestConvergeRemovesTheOtherConsumersPastAFailedRemoval(t *testing.T) {
	stuck, gone := uuid.New(), uuid.New()
	q := dbmocks.NewMockQuerier(t)
	expectPages(q, nil)
	q.EXPECT().ListExistingWebhookSubscriptionIDs(mock.Anything, mock.Anything).Return(nil, nil).Once()
	consumers := &fakeConsumers{
		existing: map[uuid.UUID]bool{stuck: true, gone: true},
		failDel:  map[uuid.UUID]bool{stuck: true},
	}

	summary, err := newTestService(t, q, consumers).ConvergeConsumers(t.Context())
	require.Error(t, err)
	assert.Contains(t, err.Error(), stuck.String())
	assert.Equal(t, 1, summary.Pruned)
	assert.Equal(t, []uuid.UUID{gone}, consumers.removed, "one consumer's failure does not hold back the next")
}

func TestConvergeGoesOnPastAFailure(t *testing.T) {
	rows := subscriptionRows(2)
	q := dbmocks.NewMockQuerier(t)
	expectPages(q, rows)
	consumers := &fakeConsumers{ensureErr: errors.New("hub unavailable")}

	summary, err := newTestService(t, q, consumers).ConvergeConsumers(t.Context())
	require.Error(t, err)
	assert.Equal(t, Convergence{Subscriptions: 2, Failed: 2}, summary)
}

func TestConvergeStopsWhenTheConsumersCannotBeListed(t *testing.T) {
	consumers := &fakeConsumers{listErr: errors.New("hub unavailable")}
	_, err := newTestService(t, dbmocks.NewMockQuerier(t), consumers).ConvergeConsumers(t.Context())
	require.Error(t, err)
}

func TestConvergeNeedsAConsumerManager(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	svc, err := NewService(Options{Store: q, Tx: txRunner{queries: q}, Logger: newTestService(t, q, nil).logger})
	require.NoError(t, err)
	_, err = svc.ConvergeConsumers(t.Context())
	require.ErrorIs(t, err, ErrConsumersUnavailable)
}
