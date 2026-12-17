// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"corbie.sh/controlplane/api"
	"corbie.sh/controlplane/api/gen"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/policy"
)

func TestRevisionToAPIRendersManifestAndDiagnostics(t *testing.T) {
	listener := testListener(mailfacts.ListenerMTA)
	row := storedRevision(t, listener, 5, statusPublished, "source", []byte{1}, policy.Dependencies{
		Names: map[policy.DepKind][]string{policy.DepRelay: {"hub"}},
	})
	row.Validation = []byte(`[{"severity":"error","line":2,"column":7,"message":"boom","hint":"fix it"}]`)
	row.PublishedBy = pointer("user-1")
	row.PublishedAt = pgTimestamp(time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC))

	out, err := revisionToAPI(row)
	require.NoError(t, err)
	assert.Equal(t, row.ID, out.ID)
	assert.Equal(t, gen.ScriptRevisionStatusPublished, out.Status)
	assert.True(t, out.Publishable)
	assert.Equal(t, []string{"hub"}, out.Dependencies.Relay)
	assert.NotNil(t, out.Dependencies.Forward, "an undeclared kind is an empty list, not null")
	require.Len(t, out.Diagnostics, 1)
	assert.Equal(t, gen.ScriptDiagnosticSeverityError, out.Diagnostics[0].Severity)
	assert.EqualValues(t, 2, out.Diagnostics[0].Line)
	assert.EqualValues(t, 7, out.Diagnostics[0].Column)
	assert.Equal(t, "fix it", out.Diagnostics[0].Hint.Or(""))
	assert.Equal(t, "user-1", out.PublishedBy.Or(""))
	assert.True(t, out.PublishedAt.IsSet())
}

func TestScriptToAPIRendersThePublishedRevision(t *testing.T) {
	listener := testListener(mailfacts.ListenerSubmission)
	row := storedRevision(t, listener, 2, statusPublished, "source", []byte{1}, policy.Dependencies{})
	script, err := scriptToAPI(Script{Listener: listener, Published: &row})
	require.NoError(t, err)
	assert.Equal(t, gen.ListenerType(mailfacts.ListenerSubmission), script.ListenerType)
	require.True(t, script.Published.IsSet())
	assert.EqualValues(t, 2, script.Published.Value.Revision)
}

func TestIntentToAPIMapsOnlyUsedFields(t *testing.T) {
	out := intentToAPI(policy.Intent{Kind: policy.KindReject, Code: 550, Text: "no", Reason: "policy"})
	assert.Equal(t, gen.ScriptIntentKindReject, out.Kind)
	assert.EqualValues(t, 550, out.Code.Or(0))
	assert.Equal(t, "no", out.Text.Or(""))
	assert.False(t, out.Header.IsSet())
	assert.False(t, out.Address.IsSet())
}

func TestSimulationResultToAPICopiesTheOutcome(t *testing.T) {
	outcome := &policy.Outcome{
		Revision: 3, Terminal: policy.Intent{Kind: policy.KindDrop}, DefaultApplied: true,
		Intents: []policy.Intent{{Kind: policy.KindHeaderSet, Header: "X-A", Value: "1"}},
		Skipped: []policy.SkippedIntent{{Intent: policy.Intent{Kind: policy.KindForwardSMTP}, Reason: "no"}},
		Logs:    []string{"line"}, Fault: &policy.Fault{Reason: policy.FaultReasonRuntime, Message: "boom", Line: 4},
		HTTPCalls: []policy.HTTPCallRecord{{Endpoint: "hook", Status: 200, DurationMS: 5, TimeoutMS: 100, RequestBytes: 2, ResponseBytes: 3}},
		Trace:     []policy.TraceEntry{{Op: "get", Detail: "mail.from"}},
		Duration:  1500 * time.Microsecond,
	}
	out := simulationResultToAPI(outcome)
	assert.EqualValues(t, 3, out.Revision)
	assert.Equal(t, gen.ScriptIntentKindDrop, out.Terminal.Kind)
	require.Len(t, out.Intents, 1)
	require.Len(t, out.Skipped, 1)
	assert.Equal(t, []string{"line"}, out.Log)
	require.True(t, out.Fault.IsSet())
	assert.Equal(t, gen.ScriptFaultReasonRuntimeError, out.Fault.Value.Reason)
	assert.EqualValues(t, 4, out.Fault.Value.Line.Or(0))
	require.Len(t, out.HTTPCalls, 1)
	assert.EqualValues(t, 5, out.HTTPCalls[0].DurationMs)
	assert.EqualValues(t, 100, out.HTTPCalls[0].TimeoutMs)
	require.Len(t, out.Trace, 1)
	assert.Equal(t, "mail.from", out.Trace[0].Detail.Or(""))
	assert.EqualValues(t, 1500, out.DurationUs)
}

// The resource's table maps every domain error to the problem the contract declares, with
// mxRaven's code.
func TestErrorsMapToProblems(t *testing.T) {
	problems, err := api.NewErrors(slog.New(slog.DiscardHandler), Errors)
	require.NoError(t, err)
	ctx := context.Background()

	notFound, ok := api.Fail[gen.GetListenerScriptRes](ctx, problems, ErrListenerNotFound).(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "listener_not_found", notFound.Response.Code)

	missingRevision, ok := api.Fail[gen.GetListenerScriptRevisionRes](ctx, problems, ErrRevisionNotFound).(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "script_revision_not_found", missingRevision.Response.Code)

	notPublished, ok := api.Fail[gen.ExportListenerScriptRes](ctx, problems, ErrNotPublished).(*gen.NotFoundHeaders)
	require.True(t, ok)
	assert.Equal(t, "script_not_published", notPublished.Response.Code)

	conflict, ok := api.Fail[gen.PublishListenerScriptRevisionRes](ctx, problems, ErrDependenciesChanged).(*gen.ConflictHeaders)
	require.True(t, ok)
	assert.Equal(t, "script_dependencies_changed", conflict.Response.Code)

	invalid, ok := api.Fail[gen.PublishListenerScriptRevisionRes](ctx, problems, ErrDependenciesInvalid).(*gen.UnprocessableContentHeaders)
	require.True(t, ok)
	assert.Equal(t, "script_dependencies_invalid", invalid.Response.Code)

	quota, ok := api.Fail[gen.CreateListenerScriptRevisionRes](ctx, problems, ErrSourceQuotaExceeded).(*gen.TooManyRequestsHeaders)
	require.True(t, ok)
	assert.Equal(t, "script_source_quota_exceeded", quota.Response.Code)

	bodyAccess, ok := api.Fail[gen.UpdateListenerScriptBodyAccessRes](ctx, problems, ErrBodyAccessNotMTA).(*gen.UnprocessableContentHeaders)
	require.True(t, ok)
	assert.Equal(t, "validation_failed", bodyAccess.Response.Code)

	bodyRequired, ok := api.Fail[gen.PublishListenerScriptRevisionRes](ctx, problems, ErrBodyAccessRequired).(*gen.UnprocessableContentHeaders)
	require.True(t, ok)
	assert.Equal(t, "validation_failed", bodyRequired.Response.Code)

	bodyInUse, ok := api.Fail[gen.UpdateListenerScriptBodyAccessRes](ctx, problems, ErrBodyAccessInUse).(*gen.ConflictHeaders)
	require.True(t, ok)
	assert.Equal(t, "script_body_access_in_use", bodyInUse.Response.Code)
}
