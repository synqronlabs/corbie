// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"

	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

type fakeWorkflowDriver struct {
	name       string
	jobTypes   []string
	processJob func(context.Context, db.WorkflowJob) error
}

func (f fakeWorkflowDriver) Name() string { return f.name }

func (f fakeWorkflowDriver) JobTypes() []string { return f.jobTypes }

func (f fakeWorkflowDriver) ScanInterval() time.Duration { return 0 }

func (f fakeWorkflowDriver) Scan(context.Context, func(context.Context, WorkflowEnqueueRequest) error) error {
	return nil
}

func (f fakeWorkflowDriver) SubscriptionSubjects() []string { return nil }

func (f fakeWorkflowDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}

func (f fakeWorkflowDriver) ProcessJob(ctx context.Context, job db.WorkflowJob) error {
	if f.processJob == nil {
		return nil
	}
	return f.processJob(ctx, job)
}

func TestServiceProcessRunnableWorkflowJobsReclaimsStaleRunningJob(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	jobID := uuid.New()
	previousWorker := "worker-1"
	processed := false

	var swept pgtype.Timestamptz
	q.EXPECT().FailAbandonedWorkflowJobs(mock.Anything, mock.Anything).RunAndReturn(func(_ context.Context, staleLockedBefore pgtype.Timestamptz) (int64, error) {
		swept = staleLockedBefore
		return 1, nil
	}).Once()
	q.EXPECT().ListRunnableWorkflowJobs(mock.Anything, mock.MatchedBy(func(arg db.ListRunnableWorkflowJobsParams) bool {
		// Abandoned final attempts are failed with the same lease bound that reclaims stale ones.
		return arg.Limit == 5 && arg.StaleLockedBefore.Valid && arg.StaleLockedBefore == swept
	})).Return([]db.WorkflowJob{
		{
			ID:       jobID,
			JobType:  "test_job",
			Status:   "running",
			Payload:  []byte(`{}`),
			LockedBy: &previousWorker,
			LockedAt: pgtype.Timestamptz{Time: time.Now().Add(-20 * time.Minute).UTC(), Valid: true},
		},
	}, nil).Once()
	q.EXPECT().StartWorkflowJob(mock.Anything, mock.MatchedBy(func(arg db.StartWorkflowJobParams) bool {
		return arg.ID == jobID &&
			arg.LockedBy != nil &&
			*arg.LockedBy == "worker-2" &&
			arg.StaleLockedBefore.Valid
	})).Return(db.WorkflowJob{
		ID:           jobID,
		JobType:      "test_job",
		Status:       "running",
		Payload:      []byte(`{}`),
		AttemptCount: 2,
	}, nil).Once()
	q.EXPECT().CompleteWorkflowJob(mock.Anything, db.CompleteWorkflowJobParams{ID: jobID, AttemptCount: 2}).Return(db.WorkflowJob{}, nil).Once()

	svc := &Service{
		logger:          slog.New(slog.DiscardHandler),
		queries:         q,
		jobBatchSize:    5,
		jobLeaseTimeout: 15 * time.Minute,
		workerID:        "worker-2",
		jobHandlers: map[string]workflowDriver{
			"test_job": fakeWorkflowDriver{
				name:     "test-driver",
				jobTypes: []string{"test_job"},
				processJob: func(_ context.Context, job db.WorkflowJob) error {
					processed = job.ID == jobID && job.AttemptCount == 2
					return nil
				},
			},
		},
	}

	svc.processRunnableWorkflowJobs(t.Context())
	assert.True(t, processed)
}

func TestServiceProcessRunnableWorkflowJobsReschedulesReclaimedFailure(t *testing.T) {
	q := dbmocks.NewMockQuerier(t)
	jobID := uuid.New()
	cause := errors.New("driver failed")

	q.EXPECT().FailAbandonedWorkflowJobs(mock.Anything, mock.Anything).Return(0, nil).Once()
	q.EXPECT().ListRunnableWorkflowJobs(mock.Anything, mock.Anything).Return([]db.WorkflowJob{
		{
			ID:      jobID,
			JobType: "test_job",
			Status:  "running",
			Payload: []byte(`{}`),
		},
	}, nil).Once()
	q.EXPECT().StartWorkflowJob(mock.Anything, mock.Anything).Return(db.WorkflowJob{
		ID:           jobID,
		JobType:      "test_job",
		Status:       "running",
		Payload:      []byte(`{}`),
		AttemptCount: 2,
	}, nil).Once()
	q.EXPECT().FailWorkflowJob(mock.Anything, mock.MatchedBy(func(arg db.FailWorkflowJobParams) bool {
		return arg.ID == jobID &&
			arg.AttemptCount == 2 &&
			arg.LastError != nil &&
			*arg.LastError == cause.Error() &&
			arg.AvailableAt.After(time.Now().UTC())
	})).Return(db.WorkflowJob{}, nil).Once()

	svc := &Service{
		logger:          slog.New(slog.DiscardHandler),
		queries:         q,
		jobBatchSize:    5,
		jobLeaseTimeout: 15 * time.Minute,
		workerID:        "worker-2",
		jobHandlers: map[string]workflowDriver{
			"test_job": fakeWorkflowDriver{
				name:     "test-driver",
				jobTypes: []string{"test_job"},
				processJob: func(context.Context, db.WorkflowJob) error {
					return cause
				},
			},
		},
	}

	svc.processRunnableWorkflowJobs(t.Context())
}

func TestWorkflowRetryDelayCapsBackoff(t *testing.T) {
	assert.Equal(t, time.Minute, workflowRetryDelay(1))
	assert.Equal(t, 32*time.Minute, workflowRetryDelay(6))
	assert.Equal(t, 32*time.Minute, workflowRetryDelay(100))
}

func TestUUIDToPG(t *testing.T) {
	id := uuid.New()
	value := uuidToPG(&id)
	assert.Equal(t, &id, value)
}
