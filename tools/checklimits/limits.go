// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// A key identifies one limit violation independently of line numbers.
type key struct {
	path     string // slash-separated, relative to the module root
	function string // "Name" or "Recv.Name"
	linter   string // "funlen", or "revive:argument-limit" for a revive rule
}

func (k key) String() string {
	return k.path + " | " + k.function + " | " + k.linter
}

type issue struct {
	FromLinter string `json:"FromLinter"`
	Text       string `json:"Text"`
	Pos        struct {
		Filename string `json:"Filename"`
		Line     int    `json:"Line"`
	} `json:"Pos"`
}

// decodeReport reads the first JSON document golangci-lint writes; anything after it is the
// human-readable summary.
func decodeReport(r io.Reader) ([]issue, error) {
	var report struct {
		Issues []issue `json:"Issues"`
	}
	if err := json.NewDecoder(r).Decode(&report); err != nil {
		return nil, fmt.Errorf("decode golangci-lint report: %w", err)
	}
	return report.Issues, nil
}

// keyIssues maps each issue to its key, remembering one position per key for the report.
func keyIssues(issues []issue, root string) (map[key]string, error) {
	files := map[string]*ast.File{}
	fset := token.NewFileSet()
	found := map[key]string{}
	for _, is := range issues {
		path := filepath.ToSlash(is.Pos.Filename)
		f, ok := files[path]
		if !ok {
			var err error
			f, err = parser.ParseFile(fset, filepath.Join(root, is.Pos.Filename), nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, fmt.Errorf("parse %s: %w", path, err)
			}
			files[path] = f
		}
		k := key{path: path, function: enclosingFunc(fset, f, is.Pos.Line), linter: linterName(is)}
		if _, seen := found[k]; !seen {
			found[k] = fmt.Sprintf("%s:%d", path, is.Pos.Line)
		}
	}
	return found, nil
}

// linterName names revive findings by rule, because revive reports several kinds of limit.
func linterName(is issue) string {
	if is.FromLinter != "revive" {
		return is.FromLinter
	}
	rule, _, _ := strings.Cut(is.Text, ":")
	return "revive:" + rule
}

// enclosingFunc names the top-level function declaration that contains line. A finding outside
// any function, which a limit linter does not produce, is keyed by the file alone.
func enclosingFunc(fset *token.FileSet, f *ast.File, line int) string {
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fset.Position(fd.Pos()).Line <= line && line <= fset.Position(fd.End()).Line {
			return funcName(fd)
		}
	}
	return "-"
}

func funcName(fd *ast.FuncDecl) string {
	if fd.Recv == nil || len(fd.Recv.List) == 0 {
		return fd.Name.Name
	}
	return receiverType(fd.Recv.List[0].Type) + "." + fd.Name.Name
}

func receiverType(e ast.Expr) string {
	switch t := e.(type) {
	case *ast.StarExpr:
		return receiverType(t.X)
	case *ast.IndexExpr:
		return receiverType(t.X)
	case *ast.IndexListExpr:
		return receiverType(t.X)
	case *ast.Ident:
		return t.Name
	default:
		return "?"
	}
}

// loadBaseline reads "path | function | linter" entries and returns each with its line number.
// A missing file is an empty baseline.
func loadBaseline(p string) (map[key]int, error) {
	b, err := os.ReadFile(p) // #nosec G304 -- the baseline path is a developer-supplied flag.
	if errors.Is(err, os.ErrNotExist) {
		return map[key]int{}, nil
	}
	if err != nil {
		return nil, err
	}
	baseline := map[key]int{}
	for i, line := range strings.Split(string(b), "\n") {
		text, _, _ := strings.Cut(line, "#")
		if text = strings.TrimSpace(text); text == "" {
			continue
		}
		fields := strings.Split(text, "|")
		if len(fields) != 3 {
			return nil, fmt.Errorf("%s:%d: want \"path | function | linter\"", p, i+1)
		}
		k := key{
			path:     strings.TrimSpace(fields[0]),
			function: strings.TrimSpace(fields[1]),
			linter:   strings.TrimSpace(fields[2]),
		}
		baseline[k] = i + 1
	}
	return baseline, nil
}

func sortedKeys[V any](m map[key]V) []key {
	return slices.SortedFunc(maps.Keys(m), func(a, b key) int {
		return cmp.Compare(a.String(), b.String())
	})
}
