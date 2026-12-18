// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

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
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"uuid"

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
	"corbie.sh/systemmail"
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
	instrumentationName    = "github.com/synqronlabs/corbie/internal/services/scheduler"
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

// Options configures the scheduler service: database, messaging, DNS, probes,
// and job polling bounds. Zero durations take safe defaults at construction.
type Options struct {
	Queries         db.Querier
	MessagingClient *messaging.Client
	DomainKeys      domainKeyReader
	DomainDNSStore  sendingDomainDNSStore
	DNS             config.ControlPlaneDNS
	PlatformMail    PlatformMailSettings
	Catalog         *systemmail.Catalog
	// Holds is the bucket edge agents watch for held workspaces. A nil bucket
	// leaves the projection to the control plane's publish only.
	Holds           HoldBucket
	SecretCleanup   secretDeleter
	TxRunner        QueryTxRunner
	DNSChecker      dnsChecker
	ProbeAddr       string
	ReadinessCheck  ReadinessCheck
	ReadinessChecks []probes.Check
	JobPollInterval time.Duration
	JobBatchSize    int32
	JobLeaseTimeout time.Duration
	WorkerID        string
	// DKIMRotationInterval is how old a domain's active DKIM key gets before the scheduler rotates
	// it; zero takes config.DefaultDKIMRotationIntervalDays.
	DKIMRotationInterval time.Duration
	// IntegrationSecrets reads relay and storage-integration secrets for the configuration
	// backfill. A nil reader leaves the backfill off.
	IntegrationSecrets integrationSecretReader
}

// Service reconciles external state via workflow drivers: it polls durable
// jobs, runs periodic scans, and serves NATS subscriptions. Use New to
// construct; Run starts polling until the context ends.
type Service struct {
	logger *slog.Logger

	queries         db.Querier
	messagingClient *messaging.Client
	domainKeys      domainKeyReader
	domainDNSStore  sendingDomainDNSStore
	dns             config.ControlPlaneDNS
	dnsChecker      dnsChecker
	probeAddr       string
	readinessCheck  ReadinessCheck
	readinessChecks []probes.Check
	jobPollInterval time.Duration
	jobBatchSize    int32
	jobLeaseTimeout time.Duration
	workerID        string
	platformMail    PlatformMailSettings
	catalog         *systemmail.Catalog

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
		logger:          logger,
		queries:         opts.Queries,
		messagingClient: opts.MessagingClient,
		domainKeys:      opts.DomainKeys,
		domainDNSStore:  opts.DomainDNSStore,
		dns:             opts.DNS,
		dnsChecker:      opts.DNSChecker,
		probeAddr:       probeAddr,
		readinessCheck:  opts.ReadinessCheck,
		readinessChecks: append([]probes.Check(nil), opts.ReadinessChecks...),
		jobPollInterval: jobPollInterval,
		jobBatchSize:    jobBatchSize,
		jobLeaseTimeout: jobLeaseTimeout,
		workerID:        workerID,
		platformMail:    opts.PlatformMail,
		catalog:         opts.Catalog,
		jobHandlers:     make(map[string]workflowDriver),
		tracer:          otel.Tracer(instrumentationName),
	}
	if service.catalog == nil {
		service.catalog = systemmail.NewCatalog()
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

	service.registerDrivers(opts, logger)
	return service
}

// registerDrivers adds every workflow the built service can run. The
// dependencies each one needs decide whether it exists: a deployment without a
// key provisioner, for example, has no DNS publication driver.
func (s *Service) registerDrivers(opts Options, logger *slog.Logger) {
	var domainKeyCleanup domainKeyCleanupStore
	if cleanup, ok := s.domainKeys.(domainKeyCleanupStore); ok {
		domainKeyCleanup = cleanup
	}
	if domainKeyStore, ok := s.domainKeys.(domainKeyProvisioner); ok && s.domainDNSStore != nil {
		s.registerDriver(newDomainDNSProvisionDriver(logger, opts.Queries, opts.TxRunner, s.domainDNSStore, domainKeyStore, controlPlaneDNSConfig(opts.DNS)))
		s.registerDriver(newDKIMRotationDriver(logger, opts.Queries, domainKeyStore, s.domainDNSStore, controlPlaneDNSConfig(opts.DNS), dkimRotationInterval(opts.DKIMRotationInterval)).withTx(opts.TxRunner))
	}
	if domainKeyCleanup != nil && s.domainDNSStore != nil {
		s.registerDriver(newDomainDNSDeprovisionDriver(logger, opts.Queries, s.domainDNSStore, domainKeyCleanup))
	}
	s.registerDriver(&dnsVerificationDriver{
		logger:       logger,
		queries:      opts.Queries,
		dns:          opts.DNS,
		dnsChecker:   s.dnsChecker,
		domainKeys:   s.domainKeys,
		platformMail: s.platformMail,
		txRunner:     opts.TxRunner,
	})
	s.registerDriver(newInboundRouteDNSVerificationDriver(logger, opts.Queries, opts.DNS, s.dnsChecker))
	if opts.Holds != nil {
		s.registerDriver(newHoldReconcileDriver(logger, opts.Queries, opts.Holds))
	}
	s.registerDriver(newRetentionDriver(logger, opts.Queries, opts.TxRunner))
	s.registerDriver(newWarmupRestartDriver(logger, opts.Queries))
	if opts.SecretCleanup != nil {
		s.registerDriver(newSecretCleanupDriver(logger, opts.Queries, opts.SecretCleanup))
	}
	if opts.IntegrationSecrets != nil {
		s.registerDriver(newIntegrationConfigBackfillDriver(logger, opts.Queries, opts.IntegrationSecrets))
	}
}

// dkimRotationInterval is the configured rotation interval, or the default when none is set, and
// never below the rotation cool-down.
func dkimRotationInterval(configured time.Duration) time.Duration {
	if configured <= 0 {
		configured = config.DefaultDKIMRotationIntervalDays * 24 * time.Hour
	}
	return max(configured, config.MinDKIMRotationIntervalDays*24*time.Hour)
}

// Run polls durable jobs, runs driver scans, and serves subscriptions until
// the context ends. Missing required dependencies abort startup with an error.
func (s *Service) Run(ctx context.Context) error {
	if s.queries == nil {
		return errors.New("scheduler requires queries")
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
	s.startJobWorker(ctx, &wg)
	s.startSystemMailWorker(ctx, &wg)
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

// startScanLoops starts every driver's scan loop.
//
// Initial scans run in registration order so prerequisite reconciliation jobs,
// such as DNS publication, are queued before their verification jobs.
// backgroundFirstScanDriver is a driver whose first scan nothing waits for, so it runs in the
// driver's scan loop instead of before the scheduler starts its workers and turns ready.
type backgroundFirstScanDriver interface {
	firstScanInBackground()
}

func (s *Service) startScanLoops(ctx context.Context, wg *sync.WaitGroup) {
	for _, driver := range s.drivers {
		if _, background := driver.(backgroundFirstScanDriver); driver.ScanInterval() <= 0 || background {
			continue
		}
		_ = s.runDriverScan(ctx, driver)
	}

	for _, driver := range s.drivers {
		interval := driver.ScanInterval()
		if interval <= 0 {
			continue
		}

		_, background := driver.(backgroundFirstScanDriver)
		wg.Add(1)
		go func(driver workflowDriver, interval time.Duration) {
			defer wg.Done()
			if background {
				_ = s.runDriverScan(ctx, driver)
			}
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
		telemetry.RecordSpanError(span, err)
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
	s.failAbandonedWorkflowJobs(ctx, staleLockedBeforeParam)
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

// failAbandonedWorkflowJobs fails the jobs whose final attempt lost its worker. No worker can claim
// them again, so without this they would stay running, outstanding, and absorbing new requests for
// good. A failure is logged and the next poll tries again.
func (s *Service) failAbandonedWorkflowJobs(ctx context.Context, staleLockedBefore pgtype.Timestamptz) {
	failed, err := s.queries.FailAbandonedWorkflowJobs(ctx, staleLockedBefore)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			telemetry.LoggerWithTrace(s.logger, ctx).ErrorContext(ctx, "failed to fail abandoned workflow jobs; retrying on the next poll", slog.String("err", err.Error()))
		}
		return
	}
	if failed > 0 {
		telemetry.LoggerWithTrace(s.logger, ctx).WarnContext(ctx, "failed workflow jobs whose final attempt lost its worker", slog.Int64("count", failed))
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
		telemetry.RecordSpanError(span, err)
		if failErr := s.failWorkflowJob(ctx, job, err); failErr != nil {
			logger.ErrorContext(ctx, "failed to mark unsupported workflow job as failed", "err", failErr)
		}
		return
	}

	if err := driver.ProcessJob(ctx, job); err != nil {
		outcome = "failed"
		telemetry.RecordSpanError(span, err)
		if failErr := s.failWorkflowJob(ctx, job, err); failErr != nil {
			logger.ErrorContext(ctx, "failed to mark workflow job as failed", "driver", driver.Name(), "err", failErr)
		}
		logger.ErrorContext(ctx, "workflow job failed", "driver", driver.Name(), "err", err)
		return
	}

	if _, err := s.queries.CompleteWorkflowJob(ctx, db.CompleteWorkflowJobParams{ID: job.ID, AttemptCount: job.AttemptCount}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		outcome = "completion_failed"
		telemetry.RecordSpanError(span, err)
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
		messaging.Durable{
			Stream:   reconciliationStreamName,
			Consumer: "reconcile-dns-verification",
			Subject:  reconcile.SubjectDNSVerificationRequested,
		},
		func() *eventsapi.DNSVerificationRequested { return &eventsapi.DNSVerificationRequested{} },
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
	_, err := s.queries.FailWorkflowJob(ctx, params)
	if errors.Is(err, pgx.ErrNoRows) {
		// Another worker owns this attempt, so it is not this worker's failure to
		// report.
		return nil
	}
	return err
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

func uuidToPG(id *uuid.UUID) *uuid.UUID {
	if id == nil {
		return nil
	}

	return id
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
