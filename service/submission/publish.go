// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"context"
	"fmt"
	"strings"

	"uuid"

	"google.golang.org/protobuf/proto"

	"corbie.sh/uuidutil"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	db "corbie.sh/store/postgres/gen"
)

const smtpEgressPoolSubjectPrefix = messaging.SMTPEgressSubjectPrefix

// publisher abstracts the NATS publishing dependency so that tests can
// substitute a fake without a real broker.
type publisher interface {
	Publish(ctx context.Context, subject string, msg proto.Message, opts ...messaging.PublishOption) error
}

// ipPoolQuerier is the DB subset required to resolve shared pool subjects.
type ipPoolQuerier interface {
	GetIPPool(ctx context.Context, poolID uuid.UUID) (db.IpPool, error)
	GetDedicatedIPLease(ctx context.Context, arg db.GetDedicatedIPLeaseParams) (db.DedicatedIpLease, error)
	ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.ListIPPoolsByStreamTypeRow, error)
}

// egressTaskPublisher routes a message's tasks and accepts them, and publishes its ledger facts.
type egressTaskPublisher struct {
	pub      publisher
	pools    ipPoolQuerier
	acceptor messageAcceptor
}

func newEgressTaskPublisher(pub publisher, pools ipPoolQuerier, acceptor messageAcceptor) *egressTaskPublisher {
	return &egressTaskPublisher{pub: pub, pools: pools, acceptor: acceptor}
}

// dedicatedPoolSubject verifies that the pool is active and leased to every task's tenant, and
// returns its subject. The pool is read once and each distinct tenant's lease once per message.
func (e *egressTaskPublisher) dedicatedPoolSubject(ctx context.Context, tasks []*events.SmtpEgressTask, rawPoolID string) (string, error) {
	if e.pools == nil {
		return "", fmt.Errorf("smtp submission ip pool querier is nil")
	}
	poolID, err := uuid.Parse(rawPoolID)
	if err != nil {
		return "", fmt.Errorf("parse dedicated pool id %q: %w", rawPoolID, err)
	}
	pool, err := e.pools.GetIPPool(ctx, poolID)
	if err != nil {
		return "", fmt.Errorf("get dedicated pool %s lifecycle: %w", poolID, err)
	}
	if pool.Status != "active" {
		return "", fmt.Errorf("dedicated pool %s is not active", poolID)
	}
	leased := make(map[uuid.UUID]struct{}, 1)
	for _, task := range tasks {
		tenantID, err := uuid.Parse(task.GetMetadata().GetTenantId())
		if err != nil {
			return "", fmt.Errorf("parse dedicated pool task tenant id %q: %w", task.GetMetadata().GetTenantId(), err)
		}
		if _, ok := leased[tenantID]; ok {
			continue
		}
		lease, err := e.pools.GetDedicatedIPLease(ctx, db.GetDedicatedIPLeaseParams{TenantID: tenantID, PoolID: poolID})
		if err != nil {
			return "", fmt.Errorf("verify dedicated pool %s lease for tenant %s: %w", poolID, tenantID, err)
		}
		if lease.TenantID != tenantID || lease.PoolID != poolID {
			return "", fmt.Errorf("dedicated pool %s is not leased to task tenant %s", poolID, tenantID)
		}
		leased[tenantID] = struct{}{}
	}
	return messaging.SMTPEgressSubjectPrefix + poolID.String(), nil
}

func submissionDedupeSource(clientMessageID, transactionRef string) string {
	if source := strings.TrimSpace(clientMessageID); source != "" {
		return source
	}
	return strings.TrimSpace(transactionRef)
}

func submissionMessageRef(tenantID, listenerID uuid.UUID, clientMessageID, transactionRef string) string {
	source := strings.TrimSpace(clientMessageID)
	if source == "" {
		return strings.TrimSpace(transactionRef)
	}
	seed := messaging.DedupeMessageID("smtp-submission-message", tenantID.String(), listenerID.String(), source)
	return uuidutil.NewSHA1(uuidutil.NameSpaceOID, []byte(seed)).String()
}

// submissionPublishDedupeID scopes a client Message-ID by tenant, listener, and
// recipient so retries collapse without letting one tenant suppress another's task.
func submissionPublishDedupeID(sourceMessageID string, task *events.SmtpEgressTask) string {
	if task == nil || task.GetMetadata() == nil || task.GetPayload() == nil {
		return messaging.DedupeMessageID("smtp-submission", sourceMessageID)
	}
	source := strings.TrimSpace(sourceMessageID)
	if source == "" {
		source = task.GetMetadata().GetTaskId()
	}
	return messaging.DedupeMessageID(
		"smtp-submission",
		source,
		task.GetMetadata().GetTenantId(),
		task.GetMetadata().GetListenerId(),
		egressTaskRecipient(task),
	)
}

// egressTaskRecipient extracts the single recipient address from a task built
// by buildEgressTasks, which always places exactly one recipient per task.
func egressTaskRecipient(task *events.SmtpEgressTask) string {
	rcptTo := task.GetPayload().GetEnvelope().GetRcptTo()
	if len(rcptTo) == 0 {
		return ""
	}
	return rcptTo[0].GetAddress()
}
