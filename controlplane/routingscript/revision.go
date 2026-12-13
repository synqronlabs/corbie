// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"encoding/json"
	"fmt"

	"corbie.sh/routing/policy"
	db "corbie.sh/store/postgres/gen"
)

// Revision statuses stored in listener_scripts.status.
const (
	statusDraft     = "draft"
	statusPublished = "published"
)

// encodeReport stores a validation report as the revision's dependency manifest and diagnostics.
// An empty manifest and an empty diagnostic list are stored as {} and [], never as JSON null, so
// every reader can decode them.
func encodeReport(report *policy.Report) (dependencies, encoded []byte, err error) {
	manifest := report.Dependencies
	if manifest.Names == nil {
		manifest.Names = map[policy.DepKind][]string{}
	}
	dependencies, err = json.Marshal(manifest)
	if err != nil {
		return nil, nil, fmt.Errorf("routingscript: encode dependencies: %w", err)
	}
	diagnostics := report.Diagnostics
	if diagnostics == nil {
		diagnostics = []policy.Diagnostic{}
	}
	encoded, err = json.Marshal(diagnostics)
	if err != nil {
		return nil, nil, fmt.Errorf("routingscript: encode diagnostics: %w", err)
	}
	return dependencies, encoded, nil
}

// decodeDependencies reads a stored manifest. A revision saved before the manifest existed has
// no rows to decode, so an empty value is an empty manifest.
func decodeDependencies(raw []byte) (policy.Dependencies, error) {
	var manifest policy.Dependencies
	if len(raw) == 0 {
		return manifest, nil
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return policy.Dependencies{}, fmt.Errorf("routingscript: decode dependencies: %w", err)
	}
	return manifest, nil
}

// decodeDiagnostics reads a revision's save-time findings.
func decodeDiagnostics(raw []byte) ([]policy.Diagnostic, error) {
	if len(raw) == 0 {
		return []policy.Diagnostic{}, nil
	}
	var diagnostics []policy.Diagnostic
	if err := json.Unmarshal(raw, &diagnostics); err != nil {
		return nil, fmt.Errorf("routingscript: decode diagnostics: %w", err)
	}
	if diagnostics == nil {
		diagnostics = []policy.Diagnostic{}
	}
	return diagnostics, nil
}

// publishable reports whether a stored revision compiled. A revision with errors has no bytecode.
func publishable(row db.ListenerScript) bool {
	return row.Bytecode != nil
}
