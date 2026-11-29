package submission

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	ledger "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	egress "corbie.sh/egresspool"
	mailledger "corbie.sh/ledger"
	db "corbie.sh/store/postgres/gen"
)

const (
	smtpEgressPoolSubjectPrefix = "smtp.egress.pool."
	smtpEgressSmarthostSubject  = "smtp.egress.smarthost"
	ipPoolTypeShared            = "shared"
)

// publisher abstracts the NATS publishing dependency so that tests can
// substitute a fake without a real broker.
type publisher interface {
	Publish(ctx context.Context, subject string, msg proto.Message, opts ...messaging.PublishOption) error
}

// ipPoolQuerier is the DB subset required to resolve shared pool subjects.
type ipPoolQuerier interface {
	GetIPPoolLifecycle(ctx context.Context, poolID uuid.UUID) (string, error)
	GetDedicatedIPLease(ctx context.Context, arg db.GetDedicatedIPLeaseParams) (db.DedicatedIpLease, error)
	ListIPPoolsByStreamType(ctx context.Context, streamType string) ([]db.IpPool, error)
}

// egressTaskPublisher resolves the per-task NATS subject and publishes.
type egressTaskPublisher struct {
	pub   publisher
	pools ipPoolQuerier
}

func newEgressTaskPublisher(pub publisher, pools ipPoolQuerier) *egressTaskPublisher {
	return &egressTaskPublisher{pub: pub, pools: pools}
}

// publish sends each task in tasks to its resolved NATS subject.
//
// Subject convention:
//   - DELIVER_DEDICATED → smtp.egress.pool.<pool_id>   (pool_id from action payload)
//   - DELIVER           → smtp.egress.pool.<pool_id>   (pool_id selected via SelectIPPool per recipient)
//   - SMARTHOST_RELAY   → smtp.egress.smarthost
func (e *egressTaskPublisher) publish(
	ctx context.Context,
	tasks []*events.SmtpEgressTask,
	delivery *smtpDelivery,
	streamType string,
	sourceMessageID string,
) (int, error) {
	attrs := []attribute.KeyValue{
		attribute.Int("corbie.smtp.egress_task_count", len(tasks)),
	}
	if streamType != "" {
		attrs = append(attrs, attribute.String("corbie.smtp.listener_stream_type", streamType))
	}
	if delivery != nil {
		attrs = append(attrs, attribute.String("corbie.smtp.routing_terminal_action_type", delivery.terminalActionType.String()))
	}
	ctx, span := otel.Tracer(instrumentationName).Start(ctx, "smtp.submission.publish_egress_tasks", trace.WithAttributes(attrs...))
	defer span.End()

	switch delivery.terminalActionType {
	case events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER_DEDICATED:
		if e.pools == nil {
			return 0, fmt.Errorf("smtp submission ip pool querier is nil")
		}
		poolID, err := uuid.Parse(delivery.poolID)
		if err != nil {
			wrappedErr := fmt.Errorf("parse dedicated pool id %q: %w", delivery.poolID, err)
			recordSpanError(span, wrappedErr)
			return 0, wrappedErr
		}
		return e.publishToDedicatedPool(ctx, span, tasks, poolID, sourceMessageID)

	case events.TerminalActionType_TERMINAL_ACTION_TYPE_DELIVER:
		allPools, err := e.pools.ListIPPoolsByStreamType(ctx, streamType)
		if err != nil {
			wrappedErr := fmt.Errorf("list ip pools for stream type %q: %w", streamType, err)
			recordSpanError(span, wrappedErr)
			return 0, wrappedErr
		}
		sharedPools := make([]db.IpPool, 0, len(allPools))
		for _, pool := range allPools {
			if pool.PoolType == ipPoolTypeShared {
				sharedPools = append(sharedPools, pool)
			}
		}
		// Every recipient's pool is selected before anything is published, so a
		// selection error publishes nothing.
		subjects := make([]string, len(tasks))
		for index, task := range tasks {
			recipient := egressTaskRecipient(task)
			selectedPool, err := egress.SelectIPPool(recipient, streamType, sharedPools)
			if err != nil {
				wrappedErr := fmt.Errorf("select shared pool for recipient %q: %w", recipient, err)
				span.SetAttributes(attribute.Int("corbie.smtp.published_task_count", 0))
				recordSpanError(span, wrappedErr)
				return 0, wrappedErr
			}
			subjects[index] = smtpEgressPoolSubjectPrefix + selectedPool.ID.String()
		}
		return e.publishTasks(ctx, span, tasks, func(index int) string { return subjects[index] }, sourceMessageID)

	case events.TerminalActionType_TERMINAL_ACTION_TYPE_SMARTHOST_RELAY:
		if delivery.poolID != "" {
			if e.pools == nil {
				return 0, fmt.Errorf("smtp submission ip pool querier is nil")
			}
			poolID, err := uuid.Parse(delivery.poolID)
			if err != nil {
				wrappedErr := fmt.Errorf("parse dedicated pool id %q: %w", delivery.poolID, err)
				recordSpanError(span, wrappedErr)
				return 0, wrappedErr
			}
			return e.publishToDedicatedPool(ctx, span, tasks, poolID, sourceMessageID)
		}
		span.SetAttributes(attribute.String("corbie.smtp.publish_subject", smtpEgressSmarthostSubject))
		return e.publishTasks(ctx, span, tasks, func(int) string { return smtpEgressSmarthostSubject }, sourceMessageID)

	default:
		wrappedErr := fmt.Errorf("no subject routing for terminal action type %v", delivery.terminalActionType)
		recordSpanError(span, wrappedErr)
		return 0, wrappedErr
	}
}

// publishToDedicatedPool verifies that poolID is active and leased to each
// task's tenant, then publishes the tasks to the pool subject. It backs both
// DELIVER_DEDICATED and pool-bound SMARTHOST_RELAY. The pool lifecycle is read
// once and each distinct tenant's lease once per message, and every check runs
// before the first publish, so a refused pool publishes nothing.
func (e *egressTaskPublisher) publishToDedicatedPool(
	ctx context.Context,
	span trace.Span,
	tasks []*events.SmtpEgressTask,
	poolID uuid.UUID,
	sourceMessageID string,
) (int, error) {
	if len(tasks) == 0 {
		return 0, nil
	}
	subject := smtpEgressPoolSubjectPrefix + poolID.String()
	// Every check runs before any publish, so a refusal publishes nothing.
	fail := func(err error) (int, error) {
		span.SetAttributes(attribute.Int("corbie.smtp.published_task_count", 0))
		recordSpanError(span, err)
		return 0, err
	}
	status, err := e.pools.GetIPPoolLifecycle(ctx, poolID)
	if err != nil {
		return fail(fmt.Errorf("get dedicated pool %s lifecycle: %w", poolID, err))
	}
	if status != "active" {
		return fail(fmt.Errorf("dedicated pool %s is not active", poolID))
	}
	leased := make(map[uuid.UUID]struct{}, 1)
	for _, task := range tasks {
		tenantID, err := uuid.Parse(task.GetMetadata().GetTenantId())
		if err != nil {
			return fail(fmt.Errorf("parse dedicated pool task tenant id %q: %w", task.GetMetadata().GetTenantId(), err))
		}
		if _, ok := leased[tenantID]; ok {
			continue
		}
		lease, err := e.pools.GetDedicatedIPLease(ctx, db.GetDedicatedIPLeaseParams{
			TenantID: tenantID,
			PoolID:   poolID,
		})
		if err != nil {
			return fail(fmt.Errorf("verify dedicated pool %s lease for tenant %s: %w", poolID, tenantID, err))
		}
		if lease.TenantID != tenantID || lease.PoolID != poolID {
			return fail(fmt.Errorf("dedicated pool %s is not leased to task tenant %s", poolID, tenantID))
		}
		leased[tenantID] = struct{}{}
	}
	span.SetAttributes(attribute.String("corbie.smtp.publish_subject", subject))
	return e.publishTasks(ctx, span, tasks, func(int) string { return subject }, sourceMessageID)
}

// publishTasks publishes every task to its subject concurrently (bounded by
// messaging.MaxConcurrentPublishes), so a multi-recipient message waits about
// one acknowledgement round trip rather than one per task. Each task's ledger
// fact still follows its own task. It reports how many tasks JetStream
// accepted; deterministic message IDs make the sender's retry after a failure
// safe.
func (e *egressTaskPublisher) publishTasks(
	ctx context.Context,
	span trace.Span,
	tasks []*events.SmtpEgressTask,
	subjectFor func(index int) string,
	sourceMessageID string,
) (int, error) {
	var published atomic.Int32
	err := messaging.PublishConcurrently(ctx, len(tasks), func(ctx context.Context, index int) error {
		subject := subjectFor(index)
		if err := e.publishSMTPEgressTask(ctx, subject, tasks[index], sourceMessageID); err != nil {
			return fmt.Errorf("publish smtp submission egress task to %q: %w", subject, err)
		}
		published.Add(1)
		return nil
	})
	span.SetAttributes(attribute.Int("corbie.smtp.published_task_count", int(published.Load())))
	if err != nil {
		recordSpanError(span, err)
		return int(published.Load()), err
	}
	return int(published.Load()), nil
}

func (e *egressTaskPublisher) publishSMTPEgressTask(ctx context.Context, subject string, task *events.SmtpEgressTask, sourceMessageID string) error {
	// A deterministic task ID means a duplicate conflict is a peer producer
	// storing the identical task, so the task is queued either way.
	if err := e.pub.Publish(ctx, subject, task, messaging.WithMessageID(submissionPublishDedupeID(sourceMessageID, task))); err != nil && !messaging.IsDuplicateMessageConflict(err) {
		return fmt.Errorf("publish egress task: %w", err)
	}
	if err := mailledger.PublishTaskCreated(
		ctx,
		e.pub,
		ledger.MailDeliveryChannel_MAIL_DELIVERY_CHANNEL_SMTP,
		mailledger.SourceSMTPSubmission,
		task,
		task.GetMetadata().GetMessageRef(),
	); err != nil {
		return fmt.Errorf("publish mail ledger task-created event: %w", err)
	}
	return nil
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
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String()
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

func spoolPathsForTasks(tasks []*events.SmtpEgressTask) []string {
	paths := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task == nil || task.GetPayload() == nil {
			continue
		}
		path := strings.TrimSpace(task.GetPayload().GetSpoolPath())
		if path == "" {
			continue
		}
		paths = append(paths, path)
	}
	return paths
}
