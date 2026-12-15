// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package scheduler

import (
	"context"
	"log/slog"
	"math"
	"time"
	"unicode/utf8"

	"uuid"

	"github.com/nats-io/nats.go/jetstream"

	"corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
	"corbie.sh/telemetry"
)

// integrationConfigBackfillInterval is how often the backfill looks for relays and storage
// integrations whose configuration is only in OpenBao. Once every row has it, a scan is one indexed
// query per table that finds nothing.
const integrationConfigBackfillInterval = 5 * time.Minute

// integrationConfigBackfillBatch is how many rows of each kind one scan fills before yielding.
const integrationConfigBackfillBatch = 32

// integrationConfigStore is what the backfill reads and writes. *db.Queries implements it.
type integrationConfigStore interface {
	ListSMTPRelaysMissingConfig(ctx context.Context, arg db.ListSMTPRelaysMissingConfigParams) ([]db.ListSMTPRelaysMissingConfigRow, error)
	BackfillSMTPRelayConfig(ctx context.Context, arg db.BackfillSMTPRelayConfigParams) (int64, error)
	ListStorageIntegrationsMissingConfig(ctx context.Context, arg db.ListStorageIntegrationsMissingConfigParams) ([]db.ListStorageIntegrationsMissingConfigRow, error)
	BackfillStorageIntegrationConfig(ctx context.Context, arg db.BackfillStorageIntegrationConfigParams) (int64, error)
}

// integrationSecretReader reads the secrets the configuration is copied from.
// *secrets.VaultTenantResourceSecretStore implements it.
type integrationSecretReader interface {
	GetSMTPRelay(ctx context.Context, tenantID uuid.UUID, ref string) (secrets.SMTPRelaySecret, error)
	GetStorageIntegration(ctx context.Context, tenantID uuid.UUID, ref string) (secrets.StorageIntegrationSecret, error)
}

// integrationConfigBackfillDriver copies the configuration of relays and storage integrations
// created before Postgres kept it, or whose credentials an older image replaced, from OpenBao into
// their rows. It writes only to a row that still points at the version it read, so it never
// overwrites a concurrent update. The password and the secret key are never copied: only their
// lengths. Each scan goes on from where the last one stopped, so rows whose secret cannot be read
// are retried on the next pass without holding back the rows after them.
type integrationConfigBackfillDriver struct {
	logger  *slog.Logger
	queries integrationConfigStore
	secrets integrationSecretReader
	// relaysAfter and storageAfter are where the next scan of each table starts; uuid.Nil starts
	// a new pass. Only the driver's one scan loop reads and writes them.
	relaysAfter  uuid.UUID
	storageAfter uuid.UUID
}

func newIntegrationConfigBackfillDriver(logger *slog.Logger, queries integrationConfigStore, secrets integrationSecretReader) *integrationConfigBackfillDriver {
	return &integrationConfigBackfillDriver{logger: logger, queries: queries, secrets: secrets}
}

func (d *integrationConfigBackfillDriver) Name() string       { return "integration-config-backfill" }
func (d *integrationConfigBackfillDriver) JobTypes() []string { return nil }
func (d *integrationConfigBackfillDriver) ScanInterval() time.Duration {
	return integrationConfigBackfillInterval
}
func (d *integrationConfigBackfillDriver) SubscriptionSubjects() []string { return nil }
func (d *integrationConfigBackfillDriver) RegisterSubscriptions(context.Context, *Service) ([]jetstream.ConsumeContext, error) {
	return nil, nil
}
func (d *integrationConfigBackfillDriver) ProcessJob(context.Context, db.WorkflowJob) error {
	return nil
}

// firstScanInBackground keeps the backfill's OpenBao reads off the scheduler's start: no other
// driver depends on it, and the API reads OpenBao for rows it has not filled yet.
func (d *integrationConfigBackfillDriver) firstScanInBackground() {}

// Scan fills one batch of relays and one of storage integrations. A secret that cannot be read is
// logged and left for the next pass; the API reads it from OpenBao meanwhile.
func (d *integrationConfigBackfillDriver) Scan(ctx context.Context, _ func(context.Context, WorkflowEnqueueRequest) error) error {
	if err := d.backfillRelays(ctx); err != nil {
		return err
	}
	return d.backfillStorage(ctx)
}

func (d *integrationConfigBackfillDriver) backfillRelays(ctx context.Context) error {
	rows, err := d.queries.ListSMTPRelaysMissingConfig(ctx, db.ListSMTPRelaysMissingConfigParams{
		AfterID: d.relaysAfter, Limit: integrationConfigBackfillBatch,
	})
	if err != nil {
		return err
	}
	d.relaysAfter = nextBackfillCursor(len(rows), func() uuid.UUID { return rows[len(rows)-1].ID })
	for _, row := range rows {
		secret, err := d.secrets.GetSMTPRelay(ctx, row.TenantID, row.VaultPath)
		if err != nil {
			d.log(ctx).WarnContext(ctx, "read relay configuration for backfill failed; retrying on the next pass", "tenant_id", row.TenantID, "relay_id", row.ID, "err", err)
			continue
		}
		if _, err := d.queries.BackfillSMTPRelayConfig(ctx, db.BackfillSMTPRelayConfigParams{
			Host: secret.Host, Port: clampInt32(secret.Port), Username: secret.Username,
			PasswordLength: credentialLength(secret.Password),
			ID:             row.ID, TenantID: row.TenantID, VaultPath: row.VaultPath,
		}); err != nil {
			return err
		}
	}
	return nil
}

func (d *integrationConfigBackfillDriver) backfillStorage(ctx context.Context) error {
	rows, err := d.queries.ListStorageIntegrationsMissingConfig(ctx, db.ListStorageIntegrationsMissingConfigParams{
		AfterID: d.storageAfter, Limit: integrationConfigBackfillBatch,
	})
	if err != nil {
		return err
	}
	d.storageAfter = nextBackfillCursor(len(rows), func() uuid.UUID { return rows[len(rows)-1].ID })
	for _, row := range rows {
		secret, err := d.secrets.GetStorageIntegration(ctx, row.TenantID, row.VaultPath)
		if err != nil {
			d.log(ctx).WarnContext(ctx, "read storage integration configuration for backfill failed; retrying on the next pass", "tenant_id", row.TenantID, "integration_id", row.ID, "err", err)
			continue
		}
		if _, err := d.queries.BackfillStorageIntegrationConfig(ctx, db.BackfillStorageIntegrationConfigParams{
			// An endpoint stored before user information was refused keeps it in OpenBao only.
			BucketName: secret.BucketName, Region: secret.Region, EndpointUrl: secret.DisplayEndpointURL(),
			ForcePathStyle: secret.ForcePathStyle, AccessKey: secret.AccessKey,
			SecretKeyLength: credentialLength(secret.SecretKey),
			ID:              row.ID, TenantID: row.TenantID, VaultPath: row.VaultPath,
		}); err != nil {
			return err
		}
	}
	return nil
}

// nextBackfillCursor is where the next scan of a table starts: after the last row of a full batch,
// or at the start again once a batch comes back short and the pass is complete.
func nextBackfillCursor(rows int, last func() uuid.UUID) uuid.UUID {
	if rows < integrationConfigBackfillBatch {
		return uuid.Nil()
	}
	return last()
}

func (d *integrationConfigBackfillDriver) log(ctx context.Context) *slog.Logger {
	return telemetry.LoggerWithTrace(d.logger, ctx)
}

// credentialLength is a credential's length in Unicode code points, as the API reports it.
func credentialLength(value string) int32 {
	return clampInt32(utf8.RuneCountInString(value))
}

// clampInt32 holds n to an integer column's range. A stored port is 1-65535 and a stored credential
// at most 4096 code points, far inside it.
func clampInt32(n int) int32 {
	switch {
	case n > math.MaxInt32:
		return math.MaxInt32
	case n < math.MinInt32:
		return math.MinInt32
	}
	return int32(n)
}
