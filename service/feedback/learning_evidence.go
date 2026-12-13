// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package feedback

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"uuid"

	chdriver "github.com/ClickHouse/clickhouse-go/v2/lib/driver"

	"corbie.sh/config"
	chconn "corbie.sh/store/clickhouse"
	clickhousemigrations "corbie.sh/store/clickhouse/migrations"
)

const mailEventHashesTable = "mail_event_hashes"

type learningEvidenceStore interface {
	FindLearningEvidence(context.Context, learningEvidenceQuery) (learningEvidence, bool, error)
}

type learningEvidenceQuery struct {
	TenantID uuid.UUID
	Hash     [32]byte
}

type learningEvidence struct {
	TenantID    uuid.UUID
	ListenerID  uuid.UUID
	HashKind    string
	Direction   string
	StreamType  string
	EventID     uuid.UUID
	MessageRef  string
	TaskID      uuid.UUID
	MatchedHash [32]byte
}

type clickHouseLearningEvidenceStore struct {
	conn     clickHouseQueryConn
	database string
}

type clickHouseQueryConn interface {
	QueryRow(context.Context, string, ...any) chdriver.Row
	Ping(context.Context) error
	Close() error
}

// NewClickHouseLearningEvidenceStore connects to ClickHouse for spam/ham
// learning evidence reads. The caller owns Close via the returned store.
func NewClickHouseLearningEvidenceStore(dsn string, cfg config.ClickHouse) (*clickHouseLearningEvidenceStore, error) {
	dsn = strings.TrimSpace(dsn)
	if dsn == "" {
		return nil, fmt.Errorf("clickhouse dsn is empty")
	}
	resolved, err := config.ResolveClickHouse(cfg)
	if err != nil {
		return nil, err
	}
	conn, err := chconn.Open(dsn, cfg.TLSCAFile)
	if err != nil {
		return nil, err
	}
	return &clickHouseLearningEvidenceStore{conn: conn, database: resolved.Database}, nil
}

// Close releases the ClickHouse connection held by the learning evidence store.
func (s *clickHouseLearningEvidenceStore) Close() error {
	if s == nil || s.conn == nil {
		return nil
	}
	return s.conn.Close()
}

// Ping verifies ClickHouse connectivity for the learning evidence store.
func (s *clickHouseLearningEvidenceStore) Ping(ctx context.Context) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("learning evidence store is not configured")
	}
	if err := s.conn.Ping(ctx); err != nil {
		return fmt.Errorf("clickhouse learning evidence ping: %w", err)
	}
	return nil
}

// VerifySchema checks that the learning evidence ClickHouse schema is applied.
func (s *clickHouseLearningEvidenceStore) VerifySchema(ctx context.Context) error {
	if s == nil || s.conn == nil {
		return fmt.Errorf("learning evidence store is not configured")
	}
	if err := clickhousemigrations.Verify(ctx, s.conn, s.database); err != nil {
		return fmt.Errorf("verify clickhouse learning evidence schema: %w", err)
	}
	return nil
}

// FindLearningEvidence looks up learning evidence for the query hash, trying rendered then accepted hashes.
func (s *clickHouseLearningEvidenceStore) FindLearningEvidence(ctx context.Context, query learningEvidenceQuery) (learningEvidence, bool, error) {
	if s == nil || s.conn == nil {
		return learningEvidence{}, false, fmt.Errorf("learning evidence store is not configured")
	}
	if query.TenantID == uuid.Nil() {
		return learningEvidence{}, false, fmt.Errorf("learning evidence tenant_id is required")
	}
	if query.Hash == [32]byte{} {
		return learningEvidence{}, false, fmt.Errorf("learning evidence hash is required")
	}

	for _, hashKind := range []string{learningHashRendered, learningHashAccepted} {
		evidence, ok, err := s.findByHashKind(ctx, query, hashKind)
		if err != nil || ok {
			return evidence, ok, err
		}
	}
	return learningEvidence{}, false, nil
}

func (s *clickHouseLearningEvidenceStore) findByHashKind(ctx context.Context, query learningEvidenceQuery, hashKind string) (learningEvidence, bool, error) {
	var evidence learningEvidence
	err := s.conn.QueryRow(ctx, learningEvidenceSQL(s.database),
		query.TenantID,
		hashKind,
		string(query.Hash[:]),
	).Scan(
		&evidence.TenantID,
		&evidence.ListenerID,
		&evidence.Direction,
		&evidence.StreamType,
		&evidence.EventID,
		&evidence.MessageRef,
		&evidence.TaskID,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return learningEvidence{}, false, nil
		}
		return learningEvidence{}, false, fmt.Errorf("query learning evidence: %w", err)
	}
	evidence.HashKind = hashKind
	evidence.MatchedHash = query.Hash
	return evidence, true, nil
}

func learningEvidenceSQL(database string) string {
	return fmt.Sprintf(`SELECT
    tenant_id,
    listener_id,
    direction,
    stream_type,
    event_id,
    message_ref,
    task_id
FROM %s.%s FINAL
WHERE tenant_id = ? AND hash_kind = ? AND hash = ?
ORDER BY occurred_at DESC, event_id DESC
LIMIT 1`, quoteClickHouseIdent(database), quoteClickHouseIdent(mailEventHashesTable))
}

func quoteClickHouseIdent(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		value = config.DefaultClickHouseDatabase
	}
	return "`" + strings.ReplaceAll(value, "`", "``") + "`"
}
