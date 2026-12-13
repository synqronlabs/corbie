// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// contract writes files into a temporary contract directory and returns the root document's path.
func contract(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	return filepath.Join(dir, "openapi.yaml")
}

func TestCheckFollowsRelativeRefs(t *testing.T) {
	root := contract(t, map[string]string{
		"openapi.yaml":             "paths:\n  /a:\n    $ref: \"./paths/a.yaml#/a\"\n",
		"paths/a.yaml":             "a:\n  schema: {$ref: \"../components/s.yaml#/S\"}\n  local: {$ref: \"#/a\"}\n",
		"components/s.yaml":        "S: {type: string}\n",
		"components/unreached.yml": "not: [valid\n",
	})

	visited, problems, err := check(root)
	require.NoError(t, err)
	assert.Empty(t, problems)
	assert.Equal(t, 3, visited, "each reachable document is read once, and an unreferenced one never")
}

func TestCheckReportsEveryRefOgenMustNotFollow(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	require.NoError(t, os.WriteFile(outside, []byte("X: {}\n"), 0o600))
	root := contract(t, map[string]string{
		"openapi.yaml": strings.Join([]string{
			"a: {$ref: \"https://example.invalid/s.yaml#/S\"}",
			"b: {$ref: \"" + filepath.ToSlash(outside) + "\"}",
			"c: {$ref: \"./missing.yaml\"}",
			"d: {$ref: \"../" + filepath.Base(filepath.Dir(outside)) + "/outside.yaml\"}",
			"e: {$ref: 1}",
			"f: {$ref: \"./broken.yaml\"}",
		}, "\n") + "\n",
		"broken.yaml": "x: [unterminated\n",
	})

	_, problems, err := check(root)
	require.NoError(t, err)
	want := []string{
		"external $ref must be relative",
		"external $ref must be relative",
		"unresolved $ref file",
		"escapes the contract's directory",
		"$ref must be a string",
		"YAML parse error",
	}
	require.Len(t, problems, len(want), "%v", problems)
	for i, fragment := range want {
		assert.Contains(t, problems[i], fragment)
	}
}

func TestCheckRejectsARefThatEscapesThroughASymlink(t *testing.T) {
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	require.NoError(t, os.WriteFile(outside, []byte("X: {}\n"), 0o600))
	root := contract(t, map[string]string{"openapi.yaml": "a: {$ref: \"./link.yaml#/X\"}\n"})
	require.NoError(t, os.Symlink(outside, filepath.Join(filepath.Dir(root), "link.yaml")))

	_, problems, err := check(root)
	require.NoError(t, err)
	require.Len(t, problems, 1)
	assert.Contains(t, problems[0], "escapes the contract's directory")
}

func TestCheckFailsWithoutARoot(t *testing.T) {
	_, _, err := check(filepath.Join(t.TempDir(), "openapi.yaml"))
	require.Error(t, err)
}
