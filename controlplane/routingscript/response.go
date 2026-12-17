// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"slices"

	"corbie.sh/controlplane/api/gen"
	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

// scriptToAPI renders a listener's script state as the API shows it.
func scriptToAPI(script Script) (gen.ListenerScript, error) {
	out := gen.ListenerScript{
		ListenerID: script.Listener.ID, ListenerType: gen.ListenerType(script.Listener.ListenerType),
		BodyAccess: script.Listener.ScriptBodyAccess,
	}
	if script.Published == nil {
		return out, nil
	}
	published, err := revisionToAPI(*script.Published)
	if err != nil {
		return gen.ListenerScript{}, err
	}
	out.Published = gen.NewOptScriptRevision(published)
	return out, nil
}

// revisionToAPI renders one stored revision with its source, manifest, and diagnostics.
func revisionToAPI(row db.ListenerScript) (gen.ScriptRevision, error) {
	dependencies, err := decodeDependencies(row.Dependencies)
	if err != nil {
		return gen.ScriptRevision{}, err
	}
	diagnostics, err := diagnosticsToAPI(row.Validation)
	if err != nil {
		return gen.ScriptRevision{}, err
	}
	out := gen.ScriptRevision{
		ID: row.ID, ListenerID: row.ListenerID, Revision: row.Revision,
		Status: gen.ScriptRevisionStatus(row.Status), Publishable: publishable(row), Source: row.Source,
		SourceSHA256: row.SourceSha256, SchemaVersion: row.SchemaVersion,
		Dependencies: dependenciesToAPI(dependencies), Diagnostics: diagnostics,
		CreatedBy: row.CreatedBy, CreatedAt: row.CreatedAt,
	}
	applyPublication(&out.PublishedBy, &out.PublishedAt, row)
	return out, nil
}

// summaryToAPI renders one revision without its source or diagnostics.
func summaryToAPI(row db.ListenerScript) gen.ScriptRevisionSummary {
	out := gen.ScriptRevisionSummary{
		ID: row.ID, ListenerID: row.ListenerID, Revision: row.Revision,
		Status: gen.ScriptRevisionStatus(row.Status), Publishable: publishable(row),
		SourceSHA256: row.SourceSha256, SchemaVersion: row.SchemaVersion,
		CreatedBy: row.CreatedBy, CreatedAt: row.CreatedAt,
	}
	applyPublication(&out.PublishedBy, &out.PublishedAt, row)
	return out
}

// applyPublication copies the optional publication fields a revision may have.
func applyPublication(publishedBy *gen.OptString, publishedAt *gen.OptDateTime, row db.ListenerScript) {
	if row.PublishedBy != nil {
		*publishedBy = gen.NewOptString(*row.PublishedBy)
	}
	if row.PublishedAt.Valid {
		*publishedAt = gen.NewOptDateTime(row.PublishedAt.Time)
	}
}

// dependenciesToAPI renders a resolved manifest, with an empty list for every kind the script does
// not declare.
func dependenciesToAPI(dependencies policy.Dependencies) gen.ScriptDependencies {
	names := func(kind policy.DepKind) []string {
		list := slices.Clone(dependencies.Names[kind])
		if list == nil {
			return []string{}
		}
		return list
	}
	return gen.ScriptDependencies{
		Forward: names(policy.DepForward), Relay: names(policy.DepRelay), Storage: names(policy.DepStorage),
		Endpoint: names(policy.DepEndpoint), Template: names(policy.DepTemplate), Pool: names(policy.DepPool),
		Sets: names(policy.DepSets),
	}
}

// diagnosticsToAPI renders a revision's save-time findings.
func diagnosticsToAPI(raw []byte) ([]gen.ScriptDiagnostic, error) {
	diagnostics, err := decodeDiagnostics(raw)
	if err != nil {
		return nil, err
	}
	out := make([]gen.ScriptDiagnostic, len(diagnostics))
	for i, diagnostic := range diagnostics {
		out[i] = gen.ScriptDiagnostic{
			Severity: gen.ScriptDiagnosticSeverity(diagnostic.Severity),
			Line:     int32(diagnostic.Line), Column: int32(diagnostic.Column), // #nosec G115 -- source positions are bounded by the 128 KiB source cap
			Message: diagnostic.Message,
		}
		if diagnostic.Hint != "" {
			out[i].Hint = gen.NewOptString(diagnostic.Hint)
		}
	}
	return out, nil
}

// intentToAPI renders one validated effect. Only the fields its kind uses are set.
func intentToAPI(intent policy.Intent) gen.ScriptIntent {
	out := gen.ScriptIntent{
		Kind: gen.ScriptIntentKind(intent.Kind), Header: optional(intent.Header), Value: optional(intent.Value),
		Address: optional(intent.Address), Ref: optional(intent.Ref), Pool: optional(intent.Pool),
		Key: optional(intent.Key), Template: optional(intent.Template), Enhanced: optional(intent.Enhanced),
		Text: optional(intent.Text), Reason: optional(intent.Reason),
	}
	if intent.Code != 0 {
		out.Code = gen.NewOptInt32(int32(intent.Code)) // #nosec G115 -- validated SMTP code
	}
	return out
}

// simulationResultToAPI renders one simulated run.
func simulationResultToAPI(outcome *policy.Outcome) gen.ScriptSimulationResult {
	result := gen.ScriptSimulationResult{
		Revision: outcome.Revision, Terminal: intentToAPI(outcome.Terminal), DefaultApplied: outcome.DefaultApplied,
		Intents: make([]gen.ScriptIntent, len(outcome.Intents)), Skipped: make([]gen.ScriptSkippedIntent, len(outcome.Skipped)),
		Log: append([]string{}, outcome.Logs...), HTTPCalls: make([]gen.ScriptHTTPCall, len(outcome.HTTPCalls)),
		Trace: make([]gen.ScriptTraceEntry, len(outcome.Trace)), DurationUs: outcome.Duration.Microseconds(),
	}
	for i, intent := range outcome.Intents {
		result.Intents[i] = intentToAPI(intent)
	}
	for i, skipped := range outcome.Skipped {
		result.Skipped[i] = gen.ScriptSkippedIntent{Intent: intentToAPI(skipped.Intent), Reason: skipped.Reason}
	}
	applyHTTPCalls(result.HTTPCalls, outcome.HTTPCalls)
	applyTrace(result.Trace, outcome.Trace)
	if outcome.Fault != nil {
		fault := gen.ScriptFault{Reason: gen.ScriptFaultReason(outcome.Fault.Reason), Message: outcome.Fault.Message}
		if outcome.Fault.Line > 0 {
			fault.Line = gen.NewOptInt32(int32(outcome.Fault.Line)) // #nosec G115 -- source line
		}
		result.Fault = gen.NewOptScriptFault(fault)
	}
	return result
}

// applyHTTPCalls copies the endpoint-call audit records; response bodies are never recorded.
func applyHTTPCalls(out []gen.ScriptHTTPCall, calls []policy.HTTPCallRecord) {
	for i, call := range calls {
		out[i] = gen.ScriptHTTPCall{
			Endpoint: call.Endpoint, Status: int32(call.Status), DurationMs: call.DurationMS, // #nosec G115 -- HTTP status
			TimeoutMs:    call.TimeoutMS,
			RequestBytes: int32(call.RequestBytes), ResponseBytes: int32(call.ResponseBytes), // #nosec G115 -- bounded by the 64 KiB caps
		}
		if call.Error != "" {
			out[i].Error = gen.NewOptString(call.Error)
		}
	}
}

// applyTrace copies the simulated run's host-call trace.
func applyTrace(out []gen.ScriptTraceEntry, entries []policy.TraceEntry) {
	for i, entry := range entries {
		out[i] = gen.ScriptTraceEntry{Op: entry.Op}
		if entry.Detail != "" {
			out[i].Detail = gen.NewOptString(entry.Detail)
		}
	}
}

func optional(value string) gen.OptString {
	if value == "" {
		return gen.OptString{}
	}
	return gen.NewOptString(value)
}
