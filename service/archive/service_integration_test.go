// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

//go:build integration

package archive

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"uuid"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	messaging "corbie.sh/bus"
	"corbie.sh/config"
	"corbie.sh/secrets"
	"corbie.sh/testutil"
	"corbie.sh/testutil/spooltest"
)

func TestIntegrationS3EgressConsumesFromNATSAndStoresObjectInSilo(t *testing.T) {
	natsClient := testutil.NewNATSClient(t)
	silo := testutil.NewSilo(t)
	bucketName := "corbie-integration"
	objectKey := "2026/05/message.eml"

	s3Client := newS3Client(silo.Endpoint)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err := s3Client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: aws.String(bucketName)})
	require.NoError(t, err)

	stored := &spooltest.Spool{}
	task := newTestTask(t, stored, time.Now().UTC())
	task.Destination.StorageRef = "archive"
	task.Destination.ObjectKey = objectKey
	expected, ok := stored.Get(task.GetPayload().GetSpoolKey())
	require.True(t, ok)

	cfg := integrationS3Config()
	cfg.ScratchDir = t.TempDir()
	service, err := New(Options{
		Config:    cfg,
		Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		Messaging: natsClient,
		Queries:   fakeStorageQueries{active: true},
		Secrets: s3IntegrationSecrets{secret: secrets.StorageIntegrationSecret{
			AccessKey:      testutil.SiloAccessKey,
			SecretKey:      testutil.SiloSecretKey,
			BucketName:     bucketName,
			Region:         "us-east-1",
			EndpointURL:    silo.Endpoint,
			ForcePathStyle: true,
		}},
		Messages: stored.Reader(),
	})
	require.NoError(t, err)
	consumer, err := service.Start(ctx)
	require.NoError(t, err)
	t.Cleanup(consumer.Stop)

	require.NoError(t, natsClient.Publish(ctx, cfg.Subject, task, messaging.WithMessageID("s3-integration-task-1")))

	got := waitForS3Object(t, ctx, s3Client, bucketName, objectKey)
	assert.True(t, bytes.Equal(expected, got))
}

func integrationS3Config() config.S3Egress {
	return config.S3Egress{
		NodeID:                  "s3-integration",
		StreamName:              messaging.S3EgressStreamName,
		Subject:                 messaging.S3EgressSubject,
		MaxConcurrent:           1,
		AckWaitSeconds:          30,
		RequestTimeoutSeconds:   10,
		MaxPayloadBytes:         1024 * 1024,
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

func newS3Client(endpoint string) *s3.Client {
	awsCfg := aws.Config{
		Region:      "us-east-1",
		Credentials: aws.NewCredentialsCache(credentials.NewStaticCredentialsProvider(testutil.SiloAccessKey, testutil.SiloSecretKey, "")),
		Retryer: func() aws.Retryer {
			return aws.NopRetryer{}
		},
	}
	return s3.NewFromConfig(awsCfg, func(options *s3.Options) {
		options.BaseEndpoint = aws.String(endpoint)
		options.UsePathStyle = true
		options.Retryer = aws.NopRetryer{}
	})
}

type s3IntegrationSecrets struct {
	secret secrets.StorageIntegrationSecret
}

func (s s3IntegrationSecrets) GetStorageIntegration(context.Context, uuid.UUID, string) (secrets.StorageIntegrationSecret, error) {
	return s.secret, nil
}

func waitForS3Object(t *testing.T, ctx context.Context, client *s3.Client, bucketName, objectKey string) []byte {
	t.Helper()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		out, err := client.GetObject(ctx, &s3.GetObjectInput{
			Bucket: aws.String(bucketName),
			Key:    aws.String(objectKey),
		})
		if err == nil {
			defer out.Body.Close()
			body, readErr := io.ReadAll(out.Body)
			require.NoError(t, readErr)
			return body
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for Silo object %s/%s: %v", bucketName, objectKey, err)
		case <-ticker.C:
		}
	}
}

func TestIntegrationArchiveReplicasShareTheWorkQueueConsumer(t *testing.T) {
	natsClient := testutil.NewNATSClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	stored := &spooltest.Spool{}
	newReplica := func(nodeID string) *Service {
		cfg := integrationS3Config()
		cfg.NodeID = nodeID
		cfg.ScratchDir = t.TempDir()
		service, err := New(Options{
			Config:    cfg,
			Logger:    slog.New(slog.NewTextHandler(io.Discard, nil)),
			Messaging: natsClient,
			Queries:   fakeStorageQueries{active: true},
			Secrets:   s3IntegrationSecrets{},
			Messages:  stored.Reader(),
		})
		require.NoError(t, err)
		return service
	}

	first, err := newReplica("archive-one").Start(ctx)
	require.NoError(t, err)
	t.Cleanup(first.Stop)
	second, err := newReplica("archive-two").Start(ctx)
	require.NoError(t, err, "a restarted replica must reuse the workqueue's one filtered consumer")
	t.Cleanup(second.Stop)
}
