package archive

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	smithy "github.com/aws/smithy-go"
	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	events "corbie.sh/api/proto/gen/corbie/v1"
	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/delivery"
	controlplane "corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

func TestValidateTaskRejectsInvalidObjectKeyAndExpiredTask(t *testing.T) {
	task := newTestTask(t, t.TempDir(), time.Now().UTC())
	task.Destination.ObjectKey = "../bad.eml"

	err := ValidateTask(task, time.Now().UTC(), 1024)
	require.Error(t, err)
	require.ErrorContains(t, err, "object_key")

	expired := newTestTask(t, t.TempDir(), time.Now().UTC().Add(-25*time.Hour))
	err = ValidateTask(expired, time.Now().UTC(), 1024)
	require.ErrorIs(t, err, errTaskExpired)
}

func TestValidateSpoolFileRejectsPathOutsideRoot(t *testing.T) {
	task := newTestTask(t, t.TempDir(), time.Now().UTC())

	err := ValidateSpoolFile(task, t.TempDir())

	require.Error(t, err)
	assert.ErrorContains(t, err, "outside configured spool root")
}

func TestHandleMessageSuccessfulUploadAcksAndEmitsStatus(t *testing.T) {
	spoolRoot := t.TempDir()
	task := newTestTask(t, spoolRoot, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered, StatusCode: http.StatusOK}}
	httpClient := &captureHTTPClient{events: make(chan StatusEvent, 4)}
	service := newTestService(spoolRoot, true, writer, httpClient)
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
	spoolRoot := t.TempDir()
	task := newTestTask(t, spoolRoot, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{
		Status:     WriteStatusDeferred,
		StatusCode: http.StatusServiceUnavailable,
		ErrorCode:  "ServiceUnavailable",
		Message:    "try later",
		RetryAfter: 2 * time.Second,
	}}
	service := newTestService(spoolRoot, true, writer, nil)
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(context.Background(), msg)

	assert.False(t, msg.acked)
	assert.True(t, msg.nacked)
	assert.Equal(t, 2*time.Second, msg.nakDelay)
	require.Equal(t, 1, writer.calls)
}

func TestHandleMessageDefersBeforeUploadWhenLedgerUnavailable(t *testing.T) {
	spoolRoot := t.TempDir()
	task := newTestTask(t, spoolRoot, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(spoolRoot, true, writer, nil)
	ctx, cancel := context.WithCancel(context.Background())
	service.ledgerPublisher = failingLedgerPublisher{err: errors.New("ledger unavailable"), onFailure: cancel}
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(ctx, msg)

	assert.False(t, msg.acked)
	assert.False(t, msg.nacked)
	assert.Zero(t, writer.calls)
}

func TestHandleMessageInactiveStorageIntegrationAcksTerminalFailure(t *testing.T) {
	spoolRoot := t.TempDir()
	task := newTestTask(t, spoolRoot, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(spoolRoot, false, writer, nil)
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(context.Background(), msg)

	assert.True(t, msg.acked)
	assert.False(t, msg.nacked)
	assert.Equal(t, 0, writer.calls)
}

func TestHandleMessageAcksSuspendedTenantWithoutUpload(t *testing.T) {
	spoolRoot := t.TempDir()
	task := newTestTask(t, spoolRoot, time.Now().UTC())
	writer := &fakeObjectWriter{result: WriteResult{Status: WriteStatusDelivered}}
	service := newTestService(spoolRoot, true, writer, nil)
	service.queries = fakeStorageQueries{active: true, suspended: true}
	msg := newFakeMsg(t, task, 1)

	service.handleMessage(context.Background(), msg)

	assert.True(t, msg.acked)
	assert.False(t, msg.nacked)
	assert.Equal(t, 0, writer.calls)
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

func newTestService(spoolRoot string, active bool, writer ObjectWriter, httpClient HTTPDoer) *Service {
	cfg := testS3Config()
	return &Service{
		cfg:        cfg,
		logger:     slog.New(slog.DiscardHandler),
		queries:    fakeStorageQueries{active: active},
		secrets:    fakeStorageSecrets{},
		writer:     writer,
		httpClient: httpClient,
		spoolRoot:  spoolRoot,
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

func newTestTask(t *testing.T, spoolRoot string, acceptedAt time.Time) *events.S3EgressTask {
	t.Helper()
	content := []byte("From: Sender <sender@example.test>\r\nTo: Support <support@example.test>\r\nSubject: Hello\r\n\r\nBody\r\n")
	path := filepath.Join(spoolRoot, "tenants", "message.eml")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, content, 0o600))
	return &events.S3EgressTask{
		Metadata: &events.EgressMetadata{
			TaskId:         uuid.NewString(),
			TenantId:       uuid.NewString(),
			ListenerId:     uuid.NewString(),
			AcceptedAtUtc:  acceptedAt.UTC().Unix(),
			MailDirection:  events.MailDirection_MAIL_DIRECTION_INBOUND,
			MailStreamType: events.MailStreamType_MAIL_STREAM_TYPE_TRANSACTIONAL,
			MessageRef:     uuid.NewString(),
		},
		Payload: &events.Payload{
			SizeBytes: int64(len(content)),
			SpoolKey:  path,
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
	return db.GetTenantHoldsRow{Access: q.suspended}, nil
}

type fakeStorageSecrets struct{}

func (fakeStorageSecrets) GetStorageIntegration(_ context.Context, _ uuid.UUID, _ string) (controlplane.StorageIntegrationSecret, error) {
	return controlplane.StorageIntegrationSecret{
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

func (w *fakeObjectWriter) WriteObject(_ context.Context, _ *events.S3EgressTask, destination StorageDestination) WriteResult {
	w.calls++
	w.destination = destination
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
