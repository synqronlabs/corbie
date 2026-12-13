// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/routing/actionvalidation"
	mailpolicy "corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

type stubForwardDestinations struct {
	destination db.SmtpForwardDestination
	err         error
}

func (s stubForwardDestinations) GetVerifiedSMTPForwardDestinationByRef(context.Context, db.GetVerifiedSMTPForwardDestinationByRefParams) (db.SmtpForwardDestination, error) {
	return s.destination, s.err
}

func TestResolveScriptOutcomeMapsTerminalsAndEffects(t *testing.T) {
	outcome := &mailpolicy.Outcome{
		Terminal: mailpolicy.Intent{Kind: mailpolicy.KindRelaySMTP, Ref: "hub", PoolID: "0190b5b4-0000-7000-8000-000000000001"},
		Intents: []mailpolicy.Intent{
			{Kind: mailpolicy.KindHeaderSet, Header: "X-Corbie-Route", Value: "tenant-acme"},
			{Kind: mailpolicy.KindArchiveS3, Ref: "archive", Key: "support/a.eml"},
			{Kind: mailpolicy.KindForwardSMTP, Ref: "owner"},
		},
	}
	destinations := stubForwardDestinations{destination: db.SmtpForwardDestination{EmailAddress: "owner@example.net"}}
	decision, err := resolveScriptOutcome(context.Background(), destinations, uuid.New(), "user@example.test", outcome)
	require.NoError(t, err)
	assert.Equal(t, actionRelay, decision.TerminalAction)
	var relay actionvalidation.SMTPRelayPayload
	require.NoError(t, json.Unmarshal(decision.TerminalActionPayload, &relay))
	assert.Equal(t, "hub", relay.RelayRef)
	assert.Equal(t, []actionvalidation.ModifyHeaderOperation{{Op: "set", Header: "X-Corbie-Route", Value: "tenant-acme"}}, decision.HeaderOperations)
	require.Len(t, decision.SideEffects, 2)
	assert.Equal(t, actionS3Store, decision.SideEffects[0].ActionType)
	assert.JSONEq(t, `{"storage_ref":"archive","object_key":"support/a.eml"}`, string(decision.SideEffects[0].ActionPayload))
	assert.Equal(t, actionSMTPForward, decision.SideEffects[1].ActionType)
	assert.Equal(t, "owner@example.net", decision.SideEffects[1].RecipientAddress)
	assert.Equal(t, "user@example.test", decision.RecipientAddress, "a forward must not change the terminal's recipient")
}

func TestResolveScriptOutcomeSkipsUnverifiedForward(t *testing.T) {
	outcome := &mailpolicy.Outcome{
		Terminal: mailpolicy.Intent{Kind: mailpolicy.KindDrop},
		Intents:  []mailpolicy.Intent{{Kind: mailpolicy.KindForwardSMTP, Ref: "gone"}},
	}
	decision, err := resolveScriptOutcome(context.Background(), stubForwardDestinations{err: pgx.ErrNoRows}, uuid.New(), "user@example.test", outcome)
	require.NoError(t, err)
	assert.Equal(t, actionDrop, decision.TerminalAction)
	assert.Empty(t, decision.SideEffects)
	require.Len(t, outcome.Skipped, 1)
	assert.Empty(t, outcome.Intents)

	_, err = resolveScriptOutcome(context.Background(), stubForwardDestinations{err: errors.New("db down")}, uuid.New(), "user@example.test", &mailpolicy.Outcome{
		Terminal: mailpolicy.Intent{Kind: mailpolicy.KindDrop},
		Intents:  []mailpolicy.Intent{{Kind: mailpolicy.KindForwardSMTP, Ref: "owner"}},
	})
	require.Error(t, err, "a resolver failure is an infrastructure fault")
}

func TestResolveScriptOutcomeDeferAndReject(t *testing.T) {
	decision, err := resolveScriptOutcome(context.Background(), nil, uuid.New(), "user@example.test", &mailpolicy.Outcome{
		Terminal: mailpolicy.Intent{Kind: mailpolicy.KindDefer, Code: 451, Enhanced: "4.3.0", Text: "try later"},
		Intents:  []mailpolicy.Intent{{Kind: mailpolicy.KindArchiveS3, Ref: "archive", Key: "a.eml"}},
	})
	require.NoError(t, err)
	assert.Equal(t, actionDefer, decision.TerminalAction)
	require.NotNil(t, decision.SMTPResponse)
	assert.Equal(t, 451, decision.SMTPResponse.Code)
	assert.Empty(t, decision.SideEffects, "a deferral discards staged effects")

	decision, err = resolveScriptOutcome(context.Background(), nil, uuid.New(), "user@example.test", &mailpolicy.Outcome{
		Terminal: mailpolicy.Intent{Kind: mailpolicy.KindReject, Code: 554, Enhanced: "5.7.23", Text: "policy"},
	})
	require.NoError(t, err)
	outcome, err := decision.outcome(1)
	require.NoError(t, err)
	assert.Equal(t, "rejected", outcome.disposition)
	assert.Equal(t, 554, outcome.smtpError.Code)
	outcome, err = decision.outcome(2)
	require.NoError(t, err)
	assert.Equal(t, "suppressed", outcome.disposition)
}

func TestEditHeaderBlockPreservesUntouchedFieldsVerbatim(t *testing.T) {
	block := []byte("DKIM-Signature: v=1; d=example.net;\r\n\th=from:subject; b=abc\r\nFrom: a@example.net\r\nSubject:   folded\r\n  continued\r\nX-Old: 1\r\nX-Old: 2\r\n")
	edited := editHeaderBlock(block, []actionvalidation.ModifyHeaderOperation{
		{Op: "remove", Header: "X-Old"},
		{Op: "set", Header: "X-Corbie-Route", Value: "a"},
		{Op: "append", Header: "X-Tag", Value: "b"},
		{Op: "set", Header: "X-Corbie-Route", Value: "c"},
	})
	assert.Equal(t, "DKIM-Signature: v=1; d=example.net;\r\n\th=from:subject; b=abc\r\nFrom: a@example.net\r\nSubject:   folded\r\n  continued\r\nX-Tag: b\r\nX-Corbie-Route: c\r\n", string(edited))
}

func TestCopyEditedMessageToSpool(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.eml")
	require.NoError(t, os.WriteFile(source, []byte("From: a@example.net\r\nX-Old: 1\r\n\r\nbody\r\n"), 0o600))
	path, total, err := copyEditedMessageToSpool(root, "out/copy.eml", source, []byte("Authentication-Results: mx; none\r\n"), []actionvalidation.ModifyHeaderOperation{{Op: "remove", Header: "x-old"}})
	require.NoError(t, err)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "Authentication-Results: mx; none\r\nFrom: a@example.net\r\n\r\nbody\r\n", string(data))
	assert.EqualValues(t, len(data), total)
}

func TestCopyEditedMessageToSpoolHandlesMessagesWithoutAHeaderBodySplit(t *testing.T) {
	appendTag := []actionvalidation.ModifyHeaderOperation{{Op: "append", Header: "X-Tag", Value: "b"}}
	tests := []struct {
		name    string
		message string
		want    string
	}{
		{name: "headers only", message: "From: a@example.net\r\n", want: "From: a@example.net\r\nX-Tag: b\r\n"},
		{name: "headers only without a final line break", message: "From: a@example.net", want: "From: a@example.net\r\nX-Tag: b\r\n"},
		// The body's blank line must not be mistaken for the end of the headers.
		{name: "empty header block", message: "\r\nbody\r\n\r\nmore\r\n", want: "X-Tag: b\r\n\r\nbody\r\n\r\nmore\r\n"},
		{name: "empty header block with LF", message: "\nbody\n\nmore\n", want: "X-Tag: b\r\n\nbody\n\nmore\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "source.eml")
			require.NoError(t, os.WriteFile(source, []byte(tt.message), 0o600))
			path, total, err := copyEditedMessageToSpool(root, "out/copy.eml", source, nil, appendTag)
			require.NoError(t, err)
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, tt.want, string(data))
			assert.EqualValues(t, len(data), total)
		})
	}
}

func TestCopyEditedMessageToSpoolRefusesAnOversizedHeaderBlock(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.eml")
	header := "X-Long: " + strings.Repeat("a", maxEditableHeaderBlock) + "\r\n\r\nbody\r\n"
	require.NoError(t, os.WriteFile(source, []byte(header), 0o600))
	_, _, err := copyEditedMessageToSpool(root, "out/copy.eml", source, nil, []actionvalidation.ModifyHeaderOperation{{Op: "remove", Header: "X-Old"}})
	require.ErrorContains(t, err, "header block exceeds")
}
