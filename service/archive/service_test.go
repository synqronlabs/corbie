// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package archive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"uuid"

	smithy "github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/delivery"
	mailnotify "corbie.sh/notify"
	"corbie.sh/secrets"
	"corbie.sh/store/objectkey"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/store/spool"
	"corbie.sh/testutil/spooltest"
)

func TestValidateTaskRejectsInvalidObjectKeyAndExpiredTask(t *testing.T) {
	task := newTestTask(t, &spooltest.Spool{}, time.Now().UTC())
	task.Destination.ObjectKey = "../bad.eml"

	err := ValidateTask(task, time.Now().UTC(), 1024)
	require.Error(t, err)
	require.ErrorContains(t, err, "object_key")

	expired := newTestTask(t, &spooltest.Spool{}, time.Now().UTC().Add(-25*time.Hour))
	err = ValidateTask(expired, time.Now().UTC(), 1024)
	require.ErrorIs(t, err, errTaskExpired)
}

func TestHandleMessageFailsAMessageThatIsGoneOrCorrupt(t *testing.T) {
	for name, mutate := range map[string]func(*events.S3EgressTask){
		"gone": func(task *events.S3EgressTask) {
			task.Payload.SpoolKey = objectkey.SpoolKey(uuid.New(), time.Now(), uuid.New())
		},
		"another digest": func(task *events.S3EgressTask) { task.Payload.Sha256 = make([]byte, 32) },
		"another size":   func(task *events.S3EgressTask) { task.Payload.SizeBytes++ },
	} {
		t.Run(name, func(t *testing.T) {
			stored := &spooltest.Spool{}
			task := newTestTask(t, stored, time.Now().UTC())
			mutate(task)
			writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
			service := newTestService(t, stored, true, writer, nil)
			msg := newFakeMsg(t, task, 1)

			service.handleMessage(context.Background(), msg)

			assert.True(t, msg.acked, "a message that cannot be read is a terminal failure")
			assert.False(t, msg.nacked)
			assert.Zero(t, writer.calls)
			assertScratchEmpty(t, service)
		})
	}
}

func TestHandleMessageDefersWhenTheSpoolCannotBeRead(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(t, stored, true, writer, nil)
	service.messages = unavailableSpool{}
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(context.Background(), msg)

	assert.True(t, msg.nacked, "a spool that cannot be read now is retried")
	assert.False(t, msg.acked)
	assert.Zero(t, writer.calls)
	assertScratchEmpty(t, service)
}

func TestHandleMessageUploadsTheHeaderBlockThenTheStoredMessage(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	task.HeaderBlock = []byte("X-Archived: yes\r\n")
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(t, stored, true, writer, nil)

	service.handleMessage(context.Background(), newFakeMsg(t, task, 1))

	object, _ := stored.Get(task.GetPayload().GetSpoolKey())
	assert.Equal(t, append([]byte("X-Archived: yes\r\n"), object...), writer.body)
	assertScratchEmpty(t, service)
}

type unavailableSpool struct{}

func (unavailableSpool) Get(context.Context, string, io.Writer) (spool.Object, error) {
	return spool.Object{}, errors.New("nats: no responders")
}

func assertScratchEmpty(t *testing.T, service *Service) {
	t.Helper()
	entries, err := os.ReadDir(service.scratchDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "the scratch copy is removed")
}

func TestHandleMessageSuccessfulUploadAcksAndEmitsStatus(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered, StatusCode: http.StatusOK}}
	httpClient := &captureHTTPClient{events: make(chan StatusEvent, 4)}
	service := newTestService(t, stored, true, writer, httpClient)
	msg := newFakeMsg(t, task, 2)

	service.handleMessage(context.Background(), msg)

	assert.True(t, msg.acked)
	assert.False(t, msg.nacked)
	require.Equal(t, 1, writer.calls)
	assert.Equal(t, "tenant-inbound-bucket", writer.destination.BucketName)
	assert.Equal(t, "http://minio.example.test", writer.destination.EndpointURL)
	assert.True(t, writer.destination.ForcePathStyle)
}

func TestHandleMessageTransientWriteNaksWithDelay(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{
		Status:     WriteStatusDeferred,
		StatusCode: http.StatusServiceUnavailable,
		ErrorCode:  "ServiceUnavailable",
		Message:    "try later",
		RetryAfter: 2 * time.Second,
	}}
	service := newTestService(t, stored, true, writer, nil)
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(context.Background(), msg)

	assert.False(t, msg.acked)
	assert.True(t, msg.nacked)
	assert.Equal(t, 2*time.Second, msg.nakDelay)
	require.Equal(t, 1, writer.calls)
}

func TestHandleMessageDefersBeforeUploadWhenLedgerUnavailable(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(t, stored, true, writer, nil)
	ctx, cancel := context.WithCancel(context.Background())
	service.ledgerPublisher = failingLedgerPublisher{err: errors.New("ledger unavailable"), onFailure: cancel}
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(ctx, msg)

	assert.False(t, msg.acked)
	assert.False(t, msg.nacked)
	assert.Zero(t, writer.calls)
}

func TestHandleMessageInactiveStorageIntegrationAcksTerminalFailure(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(t, stored, false, writer, nil)
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(context.Background(), msg)

	assert.True(t, msg.acked)
	assert.False(t, msg.nacked)
	assert.Equal(t, 0, writer.calls)
}

func TestHandleMessageAcksSuspendedTenantWithoutUpload(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(t, stored, true, writer, nil)
	service.queries = fakeStorageQueries{active: true, suspended: true}
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(context.Background(), msg)

	assert.True(t, msg.acked)
	assert.False(t, msg.nacked)
	assert.Equal(t, 0, writer.calls)
}

func TestHandleMessageAcksAnInvalidTaskAsFailed(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	task.Destination.StorageRef = ""
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(t, stored, true, writer, nil)
	transport := captureStatus(t, service)
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(context.Background(), msg)

	assert.True(t, msg.acked)
	assert.False(t, msg.nacked)
	assert.Zero(t, writer.calls)
	event := lastStatus(t, transport)
	assert.Equal(t, StatusOutcomeFailed, event.Status)
	assert.Contains(t, event.Message, "storage_ref is empty")
	assert.Zero(t, event.NextRetryAtUTC)
}

func TestHandleMessageAcksAnExpiredTaskAsExpired(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC().Add(-maxTaskAge-time.Hour))
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(t, stored, true, writer, nil)
	transport := captureStatus(t, service)
	msg := newFakeMsg(t, task, 3)

	service.handleMessage(context.Background(), msg)

	assert.True(t, msg.acked)
	assert.False(t, msg.nacked)
	assert.Zero(t, writer.calls)
	event := lastStatus(t, transport)
	assert.Equal(t, StatusOutcomeExpired, event.Status)
	assert.Equal(t, uint64(3), event.Attempt)
}

func TestHandleMessageDefersWhenTheTenantCannotBeChecked(t *testing.T) {
	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(t, stored, true, writer, nil)
	transport := captureStatus(t, service)
	service.queries = fakeStorageQueries{active: true, holdsErr: errors.New("database unavailable")}
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(context.Background(), msg)

	assert.False(t, msg.acked)
	assert.True(t, msg.nacked)
	assert.GreaterOrEqual(t, msg.nakDelay, time.Minute)
	assert.Zero(t, writer.calls)
	event := lastStatus(t, transport)
	assert.Equal(t, StatusOutcomeDeferred, event.Status)
	assert.Equal(t, "tenant suspension check failed", event.Message)
	assert.NotZero(t, event.NextRetryAtUTC)
}

// captureStatus makes service publish its status events to the returned transport.
func captureStatus(t *testing.T, service *Service) *captureS3NotificationPublisher {
	t.Helper()
	transport := &captureS3NotificationPublisher{}
	notifications, err := mailnotify.NewPublisher(transport, func(context.Context, string, string) (bool, error) {
		return true, nil
	})
	require.NoError(t, err)
	service.notifications = notifications
	return transport
}

func lastStatus(t *testing.T, transport *captureS3NotificationPublisher) StatusEvent {
	t.Helper()
	var event StatusEvent
	require.NoError(t, json.Unmarshal(transport.body, &event))
	return event
}

func TestClassifyS3WriteErrorTreatsPreconditionAsDelivered(t *testing.T) {
	result := classifyS3WriteError(&smithy.GenericAPIError{Code: "PreconditionFailed", Message: "exists"})

	assert.Equal(t, WriteStatusDelivered, result.Status)
	assert.Equal(t, "PreconditionFailed", result.ErrorCode)
}

func TestClassifyS3WriteErrorTreatsSlowDownAsDeferred(t *testing.T) {
	result := classifyS3WriteError(&smithy.GenericAPIError{Code: "SlowDown", Message: "slow down"})

	assert.Equal(t, WriteStatusDeferred, result.Status)
	assert.Equal(t, "SlowDown", result.ErrorCode)
}

func TestClassifyS3WriteErrorNamesTheFailure(t *testing.T) {
	sendErr := &smithyhttp.RequestSendError{Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}
	cases := map[string]struct {
		err   error
		class string
		fault string
	}{
		"api":       {err: &smithy.GenericAPIError{Code: "AccessDenied", Message: "denied", Fault: smithy.FaultClient}, class: "api", fault: "client"},
		"transport": {err: sendErr, class: "transport"},
		"timeout":   {err: fmt.Errorf("put: %w", context.DeadlineExceeded), class: "timeout"},
		"canceled":  {err: fmt.Errorf("put: %w", context.Canceled), class: "canceled"},
		"other":     {err: errors.New("unexpected"), class: "other"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result := classifyS3WriteError(tc.err)

			assert.Equal(t, tc.class, result.ErrorClass)
			assert.Equal(t, tc.fault, result.ErrorFault)
		})
	}
}

func TestHandleMessageLogsAWriteFailureWithoutTheObjectKey(t *testing.T) {
	cases := map[string]struct {
		status    WriteStatus
		retryable string
	}{
		"deferred": {status: WriteStatusDeferred, retryable: "true"},
		"failed":   {status: WriteStatusFailed, retryable: "false"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			stored := &spooltest.Spool{}
			task := newTestTask(t, stored, time.Now().UTC())
			task.Destination.ObjectKey = "2026/05/alice-at-example.test.eml"
			writer := &fakeObjectWriter{result: WriteResult{
				Status:     tc.status,
				StatusCode: http.StatusForbidden,
				ErrorCode:  "AccessDenied",
				ErrorFault: "client",
				ErrorClass: "api",
				Message:    "denied for 2026/05/alice-at-example.test.eml",
			}}
			service := newTestService(t, stored, true, writer, nil)
			var logs bytes.Buffer
			service.logger = slog.New(slog.NewTextHandler(&logs, nil))

			service.handleMessage(context.Background(), newFakeMsg(t, task, 1))

			out := logs.String()
			assert.Contains(t, out, "task_id="+task.GetMetadata().GetTaskId())
			assert.Contains(t, out, "tenant_id="+task.GetMetadata().GetTenantId())
			assert.Contains(t, out, "status_code=403")
			assert.Contains(t, out, "error_code=AccessDenied")
			assert.Contains(t, out, "error_fault=client")
			assert.Contains(t, out, "error_class=api")
			assert.Contains(t, out, "retryable="+tc.retryable)
			assert.Contains(t, out, "message_hash=sha256:")
			assert.NotContains(t, out, "alice-at-example", "the object key is never logged in the clear")
		})
	}
}

func newTestService(t *testing.T, stored *spooltest.Spool, active bool, writer ObjectWriter, httpClient HTTPDoer) *Service {
	t.Helper()
	cfg := testS3Config()
	return &Service{
		cfg:        cfg,
		logger:     slog.New(slog.DiscardHandler),
		queries:    fakeStorageQueries{active: active},
		secrets:    fakeStorageSecrets{},
		writer:     writer,
		httpClient: httpClient,
		messages:   stored.Reader(),
		scratchDir: t.TempDir(),
		retry:      delivery.NewRetryPolicy(cfg.Retry),
		limiters:   make(map[string]*bucketLimiter),
		rng:        rand.New(rand.NewSource(1)),
	}
}

func testS3Config() config.S3Egress {
	return config.S3Egress{
		NodeID:                  "s3-node",
		StreamName:              config.DefaultS3EgressStreamName,
		Subject:                 config.DefaultS3EgressSubject,
		MaxConcurrent:           1,
		AckWaitSeconds:          30,
		RequestTimeoutSeconds:   5,
		MaxPayloadBytes:         1024,
		PerBucketRatePerSecond:  100,
		PerBucketBurst:          100,
		PerBucketMaxConcurrency: 1,
		Retry: config.SMTPEgressRetry{
			Attempt1MinSeconds: 1,
			Attempt1MaxSeconds: 1,
			Attempt2MinSeconds: 1,
			Attempt2MaxSeconds: 1,
			Attempt3MinSeconds: 1,
			Attempt3MaxSeconds: 1,
			Attempt4MinSeconds: 1,
			Attempt4MaxSeconds: 1,
			Attempt5MinSeconds: 1,
			Attempt5MaxSeconds: 1,
		},
	}
}

// newTestTask stores a message in stored and returns an archive task for it.
func newTestTask(t *testing.T, stored *spooltest.Spool, acceptedAt time.Time) *events.S3EgressTask {
	t.Helper()
	content := []byte("From: Sender <sender@example.test>\r\nTo: Support <support@example.test>\r\nSubject: Hello\r\n\r\nBody\r\n")
	path := filepath.Join(t.TempDir(), "message.eml")
	require.NoError(t, os.WriteFile(path, content, 0o600))
	tenantID := uuid.New()
	object, err := stored.PutFile(context.Background(), objectkey.SpoolKey(tenantID, acceptedAt, uuid.New()), path)
	require.NoError(t, err)
	return &events.S3EgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:         uuid.New().String(),
			TenantId:       tenantID.String(),
			ListenerId:     uuid.New().String(),
			AcceptedAtUtc:  acceptedAt.UTC().Unix(),
			MailDirection:  events.MailDirection_MAIL_DIRECTION_INBOUND,
			MailStreamType: events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
			MessageRef:     uuid.New().String(),
		},
		Payload: &events.Payload{
			SizeBytes: object.Size,
			SpoolKey:  object.Key,
			Sha256:    object.SHA256,
			Envelope: &events.Envelope{
				MailFrom: "sender@example.test",
				RcptTo: []*events.Recipient{
					{Address: "support@example.test"},
				},
			},
		},
		Destination: &events.S3Destination{
			StorageRef: "archive",
			ObjectKey:  "2026/05/message.eml",
		},
	}
}

type fakeStorageQueries struct {
	active    bool
	suspended bool
	holdsErr  error
}

func (q fakeStorageQueries) GetStorageIntegrationByRef(_ context.Context, arg db.GetStorageIntegrationByRefParams) (db.StorageIntegration, error) {
	return db.StorageIntegration{
		ID:          uuid.New(),
		TenantID:    arg.TenantID,
		StorageRef:  arg.StorageRef,
		DisplayName: "Archive",
		IsActive:    new(q.active),
	}, nil
}

func (q fakeStorageQueries) GetTenantHolds(context.Context, uuid.UUID) (db.GetTenantHoldsRow, error) {
	return db.GetTenantHoldsRow{Access: q.suspended}, q.holdsErr
}

type fakeStorageSecrets struct{}

func (fakeStorageSecrets) GetStorageIntegration(_ context.Context, _ uuid.UUID, _ string) (secrets.StorageIntegrationSecret, error) {
	return secrets.StorageIntegrationSecret{
		AccessKey:      "AKIAIOSFODNN7EXAMPLE",
		SecretKey:      "super-secret",
		BucketName:     "tenant-inbound-bucket",
		Region:         "us-east-1",
		EndpointURL:    "http://minio.example.test",
		ForcePathStyle: true,
	}, nil
}

type fakeObjectWriter struct {
	result      WriteResult
	calls       int
	destination StorageDestination
	body        []byte
}

type failingLedgerPublisher struct {
	err       error
	onFailure func()
}

func (p failingLedgerPublisher) Publish(context.Context, string, proto.Message, ...messaging.PublishOption) error {
	if p.onFailure != nil {
		p.onFailure()
	}
	return p.err
}

func (w *fakeObjectWriter) WriteObject(_ context.Context, _ *events.S3EgressTask, destination StorageDestination, body *os.File) WriteResult {
	w.calls++
	w.destination = destination
	w.body, _ = io.ReadAll(body)
	return w.result
}

type fakeMsg struct {
	data     []byte
	metadata *jetstream.MsgMetadata
	acked    bool
	nacked   bool
	nakDelay time.Duration
}

func newFakeMsg(t *testing.T, task *events.S3EgressTask, delivered uint64) *fakeMsg {
	t.Helper()
	data, err := proto.Marshal(task)
	require.NoError(t, err)
	return &fakeMsg{
		data: data,
		metadata: &jetstream.MsgMetadata{
			NumDelivered: delivered,
		},
	}
}

func (m *fakeMsg) Metadata() (*jetstream.MsgMetadata, error) { return m.metadata, nil }
func (m *fakeMsg) Data() []byte                              { return m.data }
func (m *fakeMsg) Headers() nats.Header                      { return nil }
func (m *fakeMsg) Subject() string                           { return "" }
func (m *fakeMsg) Reply() string                             { return "" }
func (m *fakeMsg) Ack() error {
	m.acked = true
	return nil
}
func (m *fakeMsg) DoubleAck(context.Context) error { return m.Ack() }
func (m *fakeMsg) Nak() error {
	m.nacked = true
	return nil
}
func (m *fakeMsg) NakWithDelay(delay time.Duration) error {
	m.nacked = true
	m.nakDelay = delay
	return nil
}
func (m *fakeMsg) InProgress() error           { return nil }
func (m *fakeMsg) Term() error                 { return nil }
func (m *fakeMsg) TermWithReason(string) error { return nil }

type captureHTTPClient struct {
	events chan StatusEvent
}

func (c *captureHTTPClient) Do(req *http.Request) (*http.Response, error) {
	defer func() {
		_ = req.Body.Close()
	}()
	var event StatusEvent
	body, err := io.ReadAll(req.Body)
	if err == nil {
		_ = json.Unmarshal(body, &event)
	}
	c.events <- event
	return &http.Response{
		StatusCode: http.StatusNoContent,
		Header:     make(http.Header),
		Body:       io.NopCloser(bytes.NewReader(nil)),
	}, nil
}
