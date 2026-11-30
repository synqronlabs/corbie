package scheduler

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	eventsapi "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	reconcile "corbie.sh/jobs"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
	"corbie.sh/telemetry/probes"
)

const (
	reconciliationStreamName = messaging.ReconciliationStreamName
	schedulerWorkerID        = "scheduler"

	defaultJobPollInterval = time.Second
	defaultJobBatchSize    = int32(32)
	defaultJobLeaseTimeout = 15 * time.Minute
	defaultProbeAddr       = ":8082"
	instrumentationName    = "github.com/synqronlabs/mxraven/internal/services/scheduler"
)

type dnsChecker interface {
	LookupCNAME(ctx context.Context, host string) (string, error)
	LookupMX(ctx context.Context, host string) ([]*net.MX, error)
	LookupTXT(ctx context.Context, host string) ([]string, error)
}

// ReadinessCheck reports scheduler readiness for probes. A nil check reports
// ready so the probe server stays safe without explicit wiring.
type ReadinessCheck func(context.Context) error

type domainKeyReader interface {
	GetDKIMPrivateKeys(ctx context.Context, tenantID, domainID uuid.UUID) (map[string]string, error)
}

// WorkflowEnqueueRequest carries one workflow job to enqueue: tenant scope,
// job type and payload, resource identity for dedupe, trigger source, and
// retry/scheduling bounds.
type WorkflowEnqueueRequest struct {
	TenantID      *uuid.UUID
	JobType       string
	Payload       any
	ResourceType  string
	ResourceID    string
	DedupeKey     string
	TriggerSource string
	MaxAttempts   int32
	AvailableAt   time.Time
}

type workflowDriver interface {
	Name() string
	JobTypes() []string
	ScanInterval() time.Duration
	Scan(ctx context.Context, enqueue func(context.Context, WorkflowEnqueueRequest) error) error
	SubscriptionSubjects() []string
	RegisterSubscriptions(ctx context.Context, svc *Service) ([]jetstream.ConsumeContext, error)
	ProcessJob(ctx context.Context, job db.WorkflowJob) error
}

// Options configures the scheduler service: database, messaging, identity,
// DNS, probes, and job polling bounds. Zero durations take safe defaults at
// construction.
type Options struct {
	Queries                 db.Querier
	MessagingClient         *messaging.Client
	IdentityClient          identityClient
	IdentityProviderSecrets IdentityProviderSecretStore
	Identity                TenantIdentityOptions
	DomainKeys              domainKeyReader
	DomainDNSStore          sendingDomainDNSStore
	DNS                     config.ControlPlaneDNS
	PlatformMail            PlatformMailSettings
	TxRunner                QueryTxRunner
	DNSChecker              dnsChecker
	ProbeAddr               string
	ReadinessCheck          ReadinessCheck
	ReadinessChecks         []probes.Check
	JobPollInterval         time.Duration
	JobBatchSize            int32
	JobLeaseTimeout         time.Duration
	WorkerID                string
}

// Service reconciles external state via workflow drivers: it polls durable
// jobs, runs periodic scans, and serves NATS subscriptions. Use New to
// construct; Run starts polling until the context ends.
type Service struct {
	logger *slog.Logger

	queries                 db.Querier
	messagingClient         *messaging.Client
	identityClient          identityClient
	identityProviderSecrets IdentityProviderSecretStore
	domainKeys              domainKeyReader
	domainDNSStore          sendingDomainDNSStore
	dns                     config.ControlPlaneDNS
	dnsChecker              dnsChecker
	probeAddr               string
	readinessCheck          ReadinessCheck
	readinessChecks         []probes.Check
	jobPollInterval         time.Duration
	jobBatchSize            int32
	jobLeaseTimeout         time.Duration
	workerID                string
	platformMail            PlatformMailSettings
	txRunner                QueryTxRunner

	ready       atomic.Bool
	probeServer *http.Server
	drivers     []workflowDriver
	jobHandlers map[string]workflowDriver
	tracer      trace.Tracer
	metrics     schedulerMetrics
}

// New builds the scheduler service with resolved polling defaults and
// registered workflow drivers. A nil logger defaults to slog.Default.
func New(logger *slog.Logger, opts Options) *Service {
	if logger == nil {
		logger = slog.Default()
	}

	jobPollInterval := opts.JobPollInterval
	if jobPollInterval <= 0 {
		jobPollInterval = defaultJobPollInterval
	}

	jobBatchSize := opts.JobBatchSize
	if jobBatchSize <= 0 {
		jobBatchSize = defaultJobBatchSize
	}

	jobLeaseTimeout := opts.JobLeaseTimeout
	if jobLeaseTimeout <= 0 {
		jobLeaseTimeout = defaultJobLeaseTimeout
	}

	workerID := opts.WorkerID
	if workerID == "" {
		workerID = defaultSchedulerWorkerID()
	}

	probeAddr := opts.ProbeAddr
	if probeAddr == "" {
		probeAddr = defaultProbeAddr
	}

	service := &Service{
		logger:                  logger,
		queries:                 opts.Queries,
		messagingClient:         opts.MessagingClient,
		identityClient:          opts.IdentityClient,
		identityProviderSecrets: opts.IdentityProviderSecrets,
		domainKeys:              opts.DomainKeys,
		domainDNSStore:          opts.DomainDNSStore,
		dns:                     opts.DNS,
		dnsChecker:              opts.DNSChecker,
		probeAddr:               probeAddr,
		readinessCheck:          opts.ReadinessCheck,
		readinessChecks:         append([]probes.Check(nil), opts.ReadinessChecks...),
		jobPollInterval:         jobPollInterval,
		jobBatchSize:            jobBatchSize,
		jobLeaseTimeout:         jobLeaseTimeout,
		workerID:                workerID,
		platformMail:            opts.PlatformMail,
		txRunner:                opts.TxRunner,
		jobHandlers:             make(map[string]workflowDriver),
		tracer:                  otel.Tracer(instrumentationName),
	}
	metrics, err := newSchedulerMetrics(otel.Meter(instrumentationName))
	if err != nil {
		logger.Error("initialize scheduler metrics", "err", err)
	} else {
		service.metrics = metrics
	}
	if service.dnsChecker == nil {
		service.dnsChecker = newNetDNSChecker()
	}

	var domainKeyCleanup domainKeyCleanupStore
	if cleanup, ok := service.domainKeys.(domainKeyCleanupStore); ok {
		domainKeyCleanup = cleanup
	}

	if domainKeyStore, ok := service.domainKeys.(domainKeyProvisioner); ok && service.domainDNSStore != nil {
		service.registerDriver(newDomainDNSProvisionDriver(logger, opts.Queries, service.domainDNSStore, domainKeyStore, controlPlaneDNSConfig(opts.DNS)))
	}
	if domainKeyCleanup != nil && service.domainDNSStore != nil {
		service.registerDriver(newDomainDNSDeprovisionDriver(logger, opts.Queries, service.domainDNSStore, domainKeyCleanup))
	}
	service.registerDriver(newDNSVerificationDriver(logger, opts.Queries, opts.DNS, service.dnsChecker, service.domainKeys, service.platformMail, opts.TxRunner))
	service.registerDriver(newInboundRouteDNSVerificationDriver(logger, opts.Queries, opts.DNS, service.dnsChecker))
	if !isNilIdentityClient(service.identityClient) {
		service.registerDriver(newTenantIdentityDriver(logger, opts.Queries, service.identityClient, opts.Identity, service.domainDNSStore, domainKeyCleanup, opts.IdentityProviderSecrets))
	}

	return service
}

func isNilIdentityClient(client identityClient) bool {
	if client == nil {
		return true
	}
	value := reflect.ValueOf(client)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// Run polls durable jobs, runs driver scans, and serves subscriptions until
// the context ends. Missing required dependencies abort startup with an error.
func (s *Service) Run(ctx context.Context) error {
	if s.queries == nil {
		return errors.New("scheduler requires queries")
	}
	if !isNilIdentityClient(s.identityClient) && s.identityProviderSecrets == nil {
		return errors.New("scheduler requires identity provider secret storage when ZITADEL is configured")
	}

	probeErrCh, stopProbes, err := s.startProbeServer(ctx)
	if err != nil {
		return err
	}
	defer func() {
		s.ready.Store(false)
		if err := stopProbes(); err != nil {
			s.logger.Error("scheduler probe server stop failed", "err", err)
		}
	}()

	if err := s.verifyMessagingStream(ctx); err != nil {
		return err
	}

	consumers, err := s.registerSubscriptions(ctx)
	if err != nil {
		stopConsumers(consumers)
		return err
	}
	defer stopConsumers(consumers)

	var wg sync.WaitGroup
	s.startScanLoops(ctx, &wg)
	s.startTrialEndingSweep(ctx, &wg)
	s.startJobWorker(ctx, &wg)
	s.ready.Store(true)

	select {
	case <-ctx.Done():
	case err := <-probeErrCh:
		if err != nil {
			return fmt.Errorf("scheduler probe server: %w", err)
		}
	}
	s.ready.Store(false)
	wg.Wait()

	return nil
}

func (s *Service) startProbeServer(ctx context.Context) (<-chan error, func() error, error) {
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.probeAddr)
	if err != nil {
		return nil, nil, fmt.Errorf("scheduler probes: listen %s: %w", s.probeAddr, err)
	}

	s.probeServer = &http.Server{
		Addr:         s.probeAddr,
		Handler:      s.probeHandler(),
		ReadTimeout:  5 * time.Second,
		WriteTimeout: 5 * time.Second,
		IdleTimeout:  30 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		s.logger.Info("starting scheduler probe server", "addr", s.probeAddr)
		if err := s.probeServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	stop := func() error {
		if s.probeServer == nil {
			return nil
		}
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		err := s.probeServer.Shutdown(shutCtx)
		// Run reads errCh too. Prefer a serve error that is already buffered over
		// the cancellation signal so a failed probe server is reported instead of
		// dropped; ctx.Done still keeps this from waiting on a live Serve.
		var serveErr error
		select {
		case serveErr = <-errCh:
		case <-ctx.Done():
			select {
			case serveErr = <-errCh:
			default:
			}
		}
		if serveErr != nil && err == nil {
			err = fmt.Errorf("scheduler probe server serve: %w", serveErr)
		}
		return err
	}

	return errCh, stop, nil
}

func (s *Service) registerDriver(driver workflowDriver) {
	if driver == nil {
		return
	}

	s.drivers = append(s.drivers, driver)
	for _, jobType := range driver.JobTypes() {
		s.jobHandlers[jobType] = driver
	}
}

// startTrialEndingSweep runs the trial-ending sweep on its own cadence. It is not a
// workflow driver, because it queues platform mail rather than reconciliation jobs,
// and it sweeps once at startup so a restart does not delay a notice that is due.
func (s *Service) startTrialEndingSweep(ctx context.Context, wg *sync.WaitGroup) {
	sweep := func() {
		if err := s.scanTrialEndingNotices(ctx); err != nil && !errors.Is(err, context.Canceled) {
			telemetry.LoggerWithTrace(s.logger, ctx).ErrorContext(ctx, "trial ending sweep failed", slog.String("err", err.Error()))
		}
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		sweep()
		ticker := time.NewTicker(trialEndingSweepInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				sweep()
			}
		}
	}()
}

// startScanLoops starts every driver's scan loop.
//
// Initial scans run in registration order so prerequisite reconciliation jobs,
// such as DNS publication, are queued before their verification jobs.
func (s *Service) startScanLoops(ctx context.Context, wg *sync.WaitGroup) {
	for _, driver := range s.drivers {
		if driver.ScanInterval() <= 0 {
			continue
		}
		_ = s.runDriverScan(ctx, driver)
	}

	for _, driver := range s.drivers {
		interval := driver.ScanInterval()
		if interval <= 0 {
			continue
		}

		wg.Add(1)
		go func(driver workflowDriver, interval time.Duration) {
			defer wg.Done()
			s.runDriverScanLoop(ctx, driver, interval)
		}(driver, interval)
	}
}

func (s *Service) runDriverScanLoop(ctx context.Context, driver workflowDriver, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = s.runDriverScan(ctx, driver)
		}
	}
}

func (s *Service) runDriverScan(ctx context.Context, driver workflowDriver) error {
	startedAt := time.Now()
	ctx, span := s.effectiveTracer().Start(ctx, "scheduler.scan", trace.WithAttributes(attribute.String("corbie.scheduler.driver", driver.Name())))
	err := driver.Scan(ctx, s.EnqueueWorkflowJob)
	outcome := "success"
	if err != nil {
		outcome = "failed"
		span.RecordError(err)
		if !errors.Is(err, context.Canceled) {
			telemetry.LoggerWithTrace(s.logger, ctx).ErrorContext(ctx, "reconcile scan failed", slog.String("driver", driver.Name()), slog.String("err", err.Error()))
		}
	}
	s.metrics.recordOperation(ctx, "scan", outcome, driver.Name(), time.Since(startedAt))
	span.SetAttributes(attribute.String("corbie.scheduler.outcome", outcome))
	span.End()
	return err
}

func (s *Service) startJobWorker(ctx context.Context, wg *sync.WaitGroup) {
	wg.Go(func() {
		s.runJobWorker(ctx)
	})
}

func (s *Service) runJobWorker(ctx context.Context) {
	s.processRunnableWorkflowJobs(ctx)

	ticker := time.NewTicker(s.jobPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.processRunnableWorkflowJobs(ctx)
		}
	}
}

func (s *Service) processRunnableWorkflowJobs(ctx context.Context) {
	logger := telemetry.LoggerWithTrace(s.logger, ctx)
	staleLockedBefore := time.Now().UTC().Add(-s.jobLeaseTimeout)
	staleLockedBeforeParam := pgtype.Timestamptz{Time: staleLockedBefore, Valid: true}
	jobs, err := s.queries.ListRunnableWorkflowJobs(ctx, db.ListRunnableWorkflowJobsParams{
		StaleLockedBefore: staleLockedBeforeParam,
		Limit:             s.jobBatchSize,
	})
	if err != nil {
		s.metrics.recordPoll(ctx, "failed", 0)
		if !errors.Is(err, context.Canceled) {
			logger.ErrorContext(ctx, "failed to list runnable workflow jobs", slog.String("err", err.Error()))
		}
		return
	}
	s.metrics.recordPoll(ctx, "success", len(jobs))

	for _, job := range jobs {
		started, err := s.queries.StartWorkflowJob(ctx, db.StartWorkflowJobParams{
			ID:                job.ID,
			LockedBy:          stringPtr(s.workerID),
			StaleLockedBefore: staleLockedBeforeParam,
		})
		if err != nil {
			logger.DebugContext(ctx, "workflow job already claimed", slog.String("job_id", job.ID.String()), slog.String("err", err.Error()))
			continue
		}
		if job.Status == "running" {
			logger.WarnContext(ctx,
				"reclaimed stale workflow job",
				slog.String("job_id", started.ID.String()),
				slog.String("job_type", started.JobType),
				slog.Any("previous_locked_by", job.LockedBy),
				slog.Any("previous_locked_at", job.LockedAt),
				slog.Time("stale_locked_before", staleLockedBefore),
			)
		}

		s.processStartedWorkflowJob(ctx, started)
	}
}

func (s *Service) processStartedWorkflowJob(ctx context.Context, job db.WorkflowJob) {
	startedAt := time.Now()
	ctx, span := s.effectiveTracer().Start(ctx, "scheduler.process_job", trace.WithAttributes(
		attribute.String("corbie.scheduler.job_type", job.JobType),
		attribute.String("corbie.scheduler.trigger_source", job.TriggerSource),
		attribute.Int64("corbie.scheduler.attempt", int64(job.AttemptCount)),
	))
	logger := telemetry.LoggerWithTrace(s.logger, ctx).With("job_id", job.ID.String(), "job_type", job.JobType)
	outcome := "completed"
	defer func() {
		span.SetAttributes(attribute.String("corbie.scheduler.outcome", outcome))
		s.metrics.recordJob(ctx, job.JobType, job.TriggerSource, outcome, time.Since(startedAt))
		s.metrics.recordQueueAge(ctx, job.JobType, job.AvailableAt)
		span.End()
	}()

	driver, ok := s.jobHandlers[job.JobType]
	if !ok {
		outcome = "unsupported"
		err := fmt.Errorf("unsupported job type %q", job.JobType)
		span.RecordError(err)
		if failErr := s.failWorkflowJob(ctx, job, err); failErr != nil {
			logger.ErrorContext(ctx, "failed to mark unsupported workflow job as failed", "err", failErr)
		}
		return
	}

	if err := driver.ProcessJob(ctx, job); err != nil {
		outcome = "failed"
		span.RecordError(err)
		if failErr := s.failWorkflowJob(ctx, job, err); failErr != nil {
			logger.ErrorContext(ctx, "failed to mark workflow job as failed", "driver", driver.Name(), "err", failErr)
		}
		logger.ErrorContext(ctx, "workflow job failed", "driver", driver.Name(), "err", err)
		return
	}

	if _, err := s.queries.CompleteWorkflowJob(ctx, db.CompleteWorkflowJobParams{ID: job.ID, AttemptCount: job.AttemptCount}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		outcome = "completion_failed"
		span.RecordError(err)
		logger.ErrorContext(ctx, "failed to complete workflow job", "driver", driver.Name(), "err", err)
	}
}

func (s *Service) effectiveTracer() trace.Tracer {
	if s.tracer != nil {
		return s.tracer
	}
	return otel.Tracer(instrumentationName)
}

// EnqueueWorkflowJob persists one workflow job with dedupe semantics so
// duplicate triggers converge on the same active job. Empty job type or
// dedupe key returns an error.
func (s *Service) EnqueueWorkflowJob(ctx context.Context, req WorkflowEnqueueRequest) error {
	if req.JobType == "" || req.DedupeKey == "" {
		return errors.New("job type and dedupe key are required")
	}

	payload, err := marshalPayload(req.Payload)
	if err != nil {
		return err
	}

	availableAt := req.AvailableAt
	if availableAt.IsZero() {
		availableAt = time.Now().UTC()
	}

	maxAttempts := req.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 25
	}

	triggerSource := defaultString(req.TriggerSource, reconcile.TriggerSourceAPI)
	params := db.EnqueueWorkflowJobParams{
		JobType:       req.JobType,
		Payload:       json.RawMessage(payload),
		MaxAttempts:   maxAttempts,
		AvailableAt:   availableAt,
		ResourceType:  stringPtr(req.ResourceType),
		ResourceID:    stringPtr(req.ResourceID),
		DedupeKey:     stringPtr(req.DedupeKey),
		TriggerSource: triggerSource,
	}
	if req.TenantID != nil {
		params.TenantID = uuidToPG(req.TenantID)
	}

	_, err = s.queries.EnqueueWorkflowJob(ctx, params)
	outcome := "success"
	if err != nil {
		outcome = "failed"
	}
	s.metrics.recordEnqueue(ctx, req.JobType, triggerSource, outcome)
	return err
}

func (s *Service) verifyMessagingStream(ctx context.Context) error {
	if s.messagingClient == nil {
		return nil
	}

	subjects := s.subscriptionSubjects()
	if len(subjects) == 0 {
		return nil
	}

	return s.messagingClient.VerifyStream(ctx, reconciliationStreamName, subjects...)
}

func (s *Service) registerSubscriptions(ctx context.Context) ([]jetstream.ConsumeContext, error) {
	if s.messagingClient == nil {
		return nil, nil
	}

	var consumers []jetstream.ConsumeContext
	for _, driver := range s.drivers {
		driverConsumers, err := driver.RegisterSubscriptions(ctx, s)
		if err != nil {
			return consumers, err
		}
		consumers = append(consumers, driverConsumers...)
	}

	return consumers, nil
}

func (s *Service) subscriptionSubjects() []string {
	subjectSet := make(map[string]struct{})
	for _, driver := range s.drivers {
		for _, subject := range driver.SubscriptionSubjects() {
			if subject == "" {
				continue
			}
			subjectSet[subject] = struct{}{}
		}
	}

	subjects := make([]string, 0, len(subjectSet))
	for subject := range subjectSet {
		subjects = append(subjects, subject)
	}
	slices.Sort(subjects)
	return subjects
}

func (s *Service) subscribeDNSVerificationRequests(ctx context.Context, handler func(context.Context, *eventsapi.DNSVerificationRequested) error) (jetstream.ConsumeContext, error) {
	return messaging.Subscribe(
		ctx,
		s.messagingClient,
		reconciliationStreamName,
		"reconcile-dns-verification",
		reconcile.SubjectDNSVerificationRequested,
		func() *eventsapi.DNSVerificationRequested { return &eventsapi.DNSVerificationRequested{} },
		handler,
	)
}

func (s *Service) subscribeTenantIdentityRequests(ctx context.Context, handler func(context.Context, *eventsapi.TenantIdentityReconcileRequested) error) (jetstream.ConsumeContext, error) {
	return messaging.Subscribe(
		ctx,
		s.messagingClient,
		reconciliationStreamName,
		"reconcile-tenant-identity",
		reconcile.SubjectTenantIdentityReconcileRequested,
		func() *eventsapi.TenantIdentityReconcileRequested {
			return &eventsapi.TenantIdentityReconcileRequested{}
		},
		handler,
	)
}

func (s *Service) failWorkflowJob(ctx context.Context, job db.WorkflowJob, cause error) error {
	delay := workflowRetryDelay(job.AttemptCount + 1)
	params := db.FailWorkflowJobParams{
		ID:           job.ID,
		AttemptCount: job.AttemptCount,
		LastError:    stringPtr(cause.Error()),
		AvailableAt:  time.Now().UTC().Add(delay),
	}
	// The last attempt is the one that makes the failure permanent, and a terminal
	// job is never scanned again, so the failure record and the owner's notice
	// commit together. A logged-only failure here would silently lose the notice.
	var err error
	if job.AttemptCount+1 >= job.MaxAttempts {
		err = s.runInTx(ctx, func(q db.Querier) error {
			if _, failErr := q.FailWorkflowJob(ctx, params); failErr != nil {
				return failErr
			}
			return enqueueProvisioningFailureNotice(ctx, q, s.platformMail, job)
		})
	} else {
		_, err = s.queries.FailWorkflowJob(ctx, params)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		// Another worker owns this attempt, so it is not this worker's failure to
		// report.
		return nil
	}
	return err
}

// runInTx runs fn inside a transaction, or against the plain querier when no
// runner is configured.
func (s *Service) runInTx(ctx context.Context, fn func(db.Querier) error) error {
	if s.txRunner == nil {
		return fn(s.queries)
	}
	return s.txRunner.RunInTx(ctx, fn)
}

func workflowRetryDelay(attemptCount int32) time.Duration {
	if attemptCount < 1 {
		attemptCount = 1
	}
	if attemptCount > 6 {
		attemptCount = 6
	}

	return time.Duration(1<<uint(attemptCount-1)) * time.Minute
}

func marshalPayload(payload any) ([]byte, error) {
	if payload == nil {
		return []byte(`{}`), nil
	}

	bytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal workflow payload: %w", err)
	}

	return bytes, nil
}

func decodeJobPayload(job db.WorkflowJob, target any) error {
	if len(job.Payload) == 0 {
		return errors.New("empty workflow payload")
	}
	if err := json.Unmarshal(job.Payload, target); err != nil {
		return fmt.Errorf("decode workflow payload: %w", err)
	}
	return nil
}

func stopConsumers(consumers []jetstream.ConsumeContext) {
	for _, consumer := range consumers {
		consumer.Stop()
	}
}

func uuidToPG(id *uuid.UUID) pgtype.UUID {
	if id == nil {
		return pgtype.UUID{}
	}

	return pgtype.UUID{Bytes: *id, Valid: true}
}

func stringPtr(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func defaultString(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func defaultSchedulerWorkerID() string {
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		return schedulerWorkerID
	}
	return fmt.Sprintf("%s:%s:%d", schedulerWorkerID, hostname, os.Getpid())
}
