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

// contract writes a root with one path item per entry and returns the root's path.
func contract(t *testing.T, operations string) string {
	t.Helper()
	dir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "paths"), 0o750))
	root := "paths:\n  /v1/things:\n    $ref: \"./paths/things.yaml#/things\"\n"
	require.NoError(t, os.WriteFile(filepath.Join(dir, "openapi.yaml"), []byte(root), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "paths", "things.yaml"), []byte("things:\n"+operations), 0o600))
	return filepath.Join(dir, "openapi.yaml")
}

func TestReadEveryKind(t *testing.T) {
	root := contract(t, `
  parameters: []
  get:
    operationId: listThings
    x-tenant-bound: true
    x-required-scopes: [things.read]
  post:
    operationId: confirmThing
    security: []
  delete:
    operationId: purgeThings
    x-platform-only: true
    x-required-scopes: [platform.admin]
  put:
    operationId: watchThings
    x-user-bound: true
    x-required-scopes: []
`)
	policies, err := read(root)
	require.NoError(t, err)
	require.Len(t, policies, 4)
	assert.Equal(t, policy{OperationID: "confirmThing", Method: "POST", Path: "/v1/things", Public: true}, policies[0])
	assert.Equal(t, policy{OperationID: "listThings", Method: "GET", Path: "/v1/things", TenantBound: true, Scopes: []string{"things.read"}, ScopesDeclared: true}, policies[1])
	assert.Equal(t, policy{OperationID: "purgeThings", Method: "DELETE", Path: "/v1/things", PlatformOnly: true, Scopes: []string{"platform.admin"}, ScopesDeclared: true}, policies[2])
	assert.Equal(t, policy{OperationID: "watchThings", Method: "PUT", Path: "/v1/things", UserBound: true, Scopes: []string{}, ScopesDeclared: true}, policies[3])

	source, err := render("gen", policies)
	require.NoError(t, err)
	assert.Contains(t, string(source), `{Method: "GET", Path: "/v1/things", TenantBound: true, UserBound: false, PlatformOnly: false, Public: false, Scopes: []string{"things.read"}}`)
	assert.True(t, strings.HasPrefix(string(source), "// Code generated"))
}

func TestReadAcceptsAnExplicitlyEmptyScopeList(t *testing.T) {
	policies, err := read(contract(t, "  get:\n    operationId: searchThings\n    x-tenant-bound: true\n    x-required-scopes: []\n"))
	require.NoError(t, err)
	require.Len(t, policies, 1)
	assert.True(t, policies[0].ScopesDeclared)
	assert.Empty(t, policies[0].Scopes)
}

func TestReadRefusesAnUnclearPolicy(t *testing.T) {
	cases := map[string]string{
		"no kind":             "  get:\n    operationId: a\n    x-required-scopes: [s]\n",
		"two kinds":           "  get:\n    operationId: a\n    x-tenant-bound: true\n    x-platform-only: true\n    x-required-scopes: [s]\n",
		"user and tenant":     "  get:\n    operationId: a\n    x-tenant-bound: true\n    x-user-bound: true\n    x-required-scopes: [s]\n",
		"user without scopes": "  get:\n    operationId: a\n    x-user-bound: true\n",
		"bound without scope": "  get:\n    operationId: a\n    x-tenant-bound: true\n",
		"public with scope":   "  get:\n    operationId: a\n    security: []\n    x-required-scopes: [s]\n",
		"no operationId":      "  get:\n    x-tenant-bound: true\n    x-required-scopes: [s]\n",
		"repeated id":         "  get:\n    operationId: a\n    security: []\n  post:\n    operationId: a\n    security: []\n",
		"security not empty":  "  get:\n    operationId: a\n    security: [{BearerAuth: []}]\n",
	}
	for name, operations := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := read(contract(t, operations))
			require.Error(t, err)
		})
	}
}

func TestReadTheContract(t *testing.T) {
	root := filepath.Join("..", "..", "openapi", "openapi.yaml")
	if _, err := os.Stat(root); err != nil {
		t.Skip("the contract is not in this tree yet")
	}
	policies, err := read(root)
	require.NoError(t, err, "every operation in the contract declares a clear policy")
	require.NotEmpty(t, policies)
}
