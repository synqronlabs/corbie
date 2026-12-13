// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// checker walks the documents reachable from the root, each once.
type checker struct {
	dir      string
	visited  map[string]bool
	problems []string
}

// check walks the contract from root and returns how many documents it read and every problem.
func check(root string) (int, []string, error) {
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return 0, nil, err
	}
	if _, err := os.Stat(rootPath); err != nil {
		return 0, nil, err
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(rootPath))
	if err != nil {
		return 0, nil, err
	}
	c := &checker{dir: dir, visited: map[string]bool{}}
	c.document(filepath.Join(dir, filepath.Base(rootPath)))
	return len(c.visited), c.problems, nil
}

func (c *checker) failf(format string, args ...any) {
	c.problems = append(c.problems, fmt.Sprintf(format, args...))
}

// document reads one YAML file and checks every reference in it.
func (c *checker) document(path string) {
	if c.visited[path] {
		return
	}
	c.visited[path] = true
	data, err := os.ReadFile(path) // #nosec G304 -- the path is inside the contract's directory
	if err != nil {
		c.failf("%s: %v", c.rel(path), err)
		return
	}
	var node yaml.Node
	if err := yaml.Unmarshal(data, &node); err != nil {
		c.failf("%s: YAML parse error: %v", c.rel(path), err)
		return
	}
	c.node(&node, path)
}

// node checks the $ref of a mapping, if it has one, then every child.
func (c *checker) node(n *yaml.Node, source string) {
	if n.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(n.Content); i += 2 {
			if n.Content[i].Value == "$ref" {
				c.ref(n.Content[i+1], source)
			}
		}
	}
	for _, child := range n.Content {
		c.node(child, source)
	}
}

// ref checks one $ref value and follows it when it names a file inside the contract.
func (c *checker) ref(value *yaml.Node, source string) {
	if value.Kind != yaml.ScalarNode || value.Tag != "!!str" {
		c.failf("%s:%d: $ref must be a string", c.rel(source), value.Line)
		return
	}
	file, _, _ := strings.Cut(value.Value, "#")
	if file == "" {
		return
	}
	u, err := url.Parse(file)
	if err != nil {
		c.failf("%s:%d: invalid $ref %q: %v", c.rel(source), value.Line, value.Value, err)
		return
	}
	if u.Scheme != "" || u.Host != "" || filepath.IsAbs(file) {
		c.failf("%s:%d: external $ref must be relative to the contract: %q", c.rel(source), value.Line, value.Value)
		return
	}
	target := filepath.Join(filepath.Dir(source), filepath.FromSlash(file))
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() {
		c.failf("%s:%d: unresolved $ref file %q", c.rel(source), value.Line, value.Value)
		return
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		c.failf("%s:%d: unresolved $ref file %q: %v", c.rel(source), value.Line, value.Value, err)
		return
	}
	if !strings.HasPrefix(resolved, c.dir+string(filepath.Separator)) {
		c.failf("%s:%d: $ref escapes the contract's directory: %q", c.rel(source), value.Line, value.Value)
		return
	}
	c.document(resolved)
}

// rel names a path relative to the contract's directory, for messages.
func (c *checker) rel(path string) string {
	if r, err := filepath.Rel(c.dir, path); err == nil {
		return r
	}
	return path
}
