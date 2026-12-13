// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// policy is one operation's declared policy.
type policy struct {
	OperationID  string
	Method       string
	Path         string
	TenantBound  bool
	UserBound    bool
	PlatformOnly bool
	Public       bool
	Scopes       []string
	// ScopesDeclared is set when the operation names x-required-scopes, even as an empty list: an
	// operation that filters what it returns by the caller's scopes declares none of its own.
	ScopesDeclared bool
}

// methods are the HTTP methods an OpenAPI path item may hold operations for.
var methods = []string{"get", "put", "post", "delete", "options", "head", "patch", "trace"}

// operation is the part of an OpenAPI operation the policy reads.
type operation struct {
	OperationID  string                 `yaml:"operationId"`
	TenantBound  bool                   `yaml:"x-tenant-bound"`
	UserBound    bool                   `yaml:"x-user-bound"`
	PlatformOnly bool                   `yaml:"x-platform-only"`
	Scopes       *[]string              `yaml:"x-required-scopes"`
	Security     *[]map[string][]string `yaml:"security"`
}

// read returns every operation's policy, sorted by operationId.
func read(root string) ([]policy, error) {
	var doc struct {
		Paths map[string]map[string]any `yaml:"paths"`
	}
	if err := load(root, &doc); err != nil {
		return nil, err
	}
	var policies []policy
	seen := map[string]bool{}
	for path, item := range doc.Paths {
		items, err := resolveItem(filepath.Dir(root), item)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		for _, p := range items {
			p.Path = path
			if err := p.check(); err != nil {
				return nil, err
			}
			if seen[p.OperationID] {
				return nil, fmt.Errorf("operationId %s repeats", p.OperationID)
			}
			seen[p.OperationID] = true
			policies = append(policies, p)
		}
	}
	slices.SortFunc(policies, func(a, b policy) int { return strings.Compare(a.OperationID, b.OperationID) })
	return policies, nil
}

// resolveItem follows a path item's $ref, if it has one, and reads its operations.
func resolveItem(dir string, item map[string]any) ([]policy, error) {
	ref, _ := item["$ref"].(string)
	if ref == "" {
		return nil, errors.New("a path item must be a $ref into paths/, as every one in the contract is")
	}
	file, key, ok := strings.Cut(ref, "#/")
	if !ok || file == "" || strings.Contains(key, "/") {
		return nil, fmt.Errorf("$ref %q is not <file>#/<key>", ref)
	}
	var items map[string]map[string]yaml.Node
	if err := load(filepath.Join(dir, file), &items); err != nil {
		return nil, err
	}
	pathItem, ok := items[key]
	if !ok {
		return nil, fmt.Errorf("$ref %q names no path item", ref)
	}
	var out []policy
	for _, method := range methods {
		node, ok := pathItem[method]
		if !ok {
			continue
		}
		var op operation
		if err := node.Decode(&op); err != nil {
			return nil, fmt.Errorf("%s %s: %w", method, ref, err)
		}
		out = append(out, policy{
			OperationID: op.OperationID, Method: strings.ToUpper(method),
			TenantBound: op.TenantBound, UserBound: op.UserBound, PlatformOnly: op.PlatformOnly,
			Public: op.Security != nil && len(*op.Security) == 0,
		}.withScopes(op.Scopes))
	}
	return out, nil
}

// check requires one kind per operation and scopes on every operation that is not public.
func (p policy) check() error {
	kinds := 0
	for _, k := range []bool{p.TenantBound, p.UserBound, p.PlatformOnly, p.Public} {
		if k {
			kinds++
		}
	}
	switch {
	case p.OperationID == "":
		return fmt.Errorf("%s %s has no operationId", p.Method, p.Path)
	case kinds != 1:
		return fmt.Errorf("%s must be exactly one of x-tenant-bound, x-user-bound, x-platform-only, or public (security: [])", p.OperationID)
	case !p.Public && !p.ScopesDeclared:
		return fmt.Errorf("%s does not declare x-required-scopes", p.OperationID)
	case p.Public && len(p.Scopes) != 0:
		return fmt.Errorf("%s is public but names x-required-scopes", p.OperationID)
	}
	return nil
}

// withScopes records the operation's declared scopes, if it declares any.
func (p policy) withScopes(scopes *[]string) policy {
	if scopes != nil {
		p.Scopes = *scopes
		p.ScopesDeclared = true
	}
	return p
}

func load(path string, into any) error {
	data, err := os.ReadFile(path) // #nosec G304 -- a contract file named by the make target
	if err != nil {
		return err
	}
	if err := yaml.Unmarshal(data, into); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
