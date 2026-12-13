// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel"

	"corbie.sh/accept"
)

// A pod out of sessions or scratch answers a new session 421 (core/docs/design/delivery.md).
func TestNewSessionAnswers421WhenThePodIsFull(t *testing.T) {
	metrics, err := newMetrics(otel.Meter("smtp-submission-test"))
	require.NoError(t, err)
	b := &backend{
		logger: slog.New(slog.DiscardHandler), tracer: otel.Tracer("smtp-submission-test"), metrics: metrics,
		capacity: accept.NewCapacity(1, 1<<20),
	}
	conn, cleanup := newAuthenticatedSubmissionTestConn(t)
	defer cleanup()

	first, err := b.NewSession(conn)
	require.NoError(t, err)
	_, err = b.NewSession(conn)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 421, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 3, 2}, smtpErr.EnhancedCode)

	require.NoError(t, first.Logout())
	require.NoError(t, first.Logout(), "a second logout returns no slot twice")
	second, err := b.NewSession(conn)
	require.NoError(t, err, "a session that logs out frees its slot")
	_, err = b.NewSession(conn)
	require.Error(t, err)
	require.NoError(t, second.Logout())
}
