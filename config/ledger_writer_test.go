// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveLedgerWriterNormalizesAndDefaults(t *testing.T) {
	cfg := validLedgerWriterConfig()
	cfg.NodeID = "  ledger-1  "
	cfg.StreamName = ""
	cfg.Subject = ""
	cfg.SubjectWildcard = ""
	cfg.ConsumerName = ""

	resolved, err := ResolveLedgerWriter(cfg)
	require.NoError(t, err)

	assert.Equal(t, "ledger-1", resolved.NodeID)
	assert.Equal(t, DefaultLedgerWriterStreamName, resolved.StreamName)
	assert.Equal(t, DefaultLedgerWriterSubject, resolved.Subject)
	assert.Equal(t, DefaultLedgerWriterSubjectWildcard, resolved.SubjectWildcard)
	assert.Equal(t, DefaultLedgerWriterConsumerName, resolved.ConsumerName)
}

func TestResolveLedgerWriterRejectsInvalidBatchSettings(t *testing.T) {
	cfg := validLedgerWriterConfig()
	cfg.BatchSize = 0

	_, err := ResolveLedgerWriter(cfg)

	require.Error(t, err)
	assert.ErrorContains(t, err, "ledger_writer.batch_size")
}

func validLedgerWriterConfig() LedgerWriter {
	return LedgerWriter{
		NodeID:               "ledger-node",
		BatchSize:            100,
		FlushIntervalMS:      1000,
		AckWaitSeconds:       30,
		MaxPending:           1000,
		InsertTimeoutSeconds: 5,
	}
}
