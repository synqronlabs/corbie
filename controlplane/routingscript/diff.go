// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"fmt"
	"strconv"
	"strings"
)

// diffContext is the number of unchanged lines a hunk keeps on each side.
const diffContext = 3

// maxDiffCells bounds the LCS table a source diff builds. A pair of very large scripts falls back
// to a whole-file replacement, which is still an honest diff and keeps the audit bounded.
const maxDiffCells = 1_000_000

// diffOp is one line of a unified diff: unchanged, removed, or added.
type diffOp struct {
	kind byte
	line string
}

// unifiedDiff renders a unified diff between two source texts. Labels name the sides in the
// header, as "revision 3" or "(none)".
func unifiedDiff(from, to, fromLabel, toLabel string) string {
	ops := diffOps(splitLines(from), splitLines(to))
	var b strings.Builder
	fmt.Fprintf(&b, "--- %s\n+++ %s\n", fromLabel, toLabel)
	for start := 0; start < len(ops); {
		if ops[start].kind == ' ' {
			start++
			continue
		}
		lo := max(0, start-diffContext)
		hi := min(len(ops), start+diffContext+1)
		for {
			next := nextChange(ops, hi)
			if next < 0 || next > hi+diffContext {
				break
			}
			hi = min(len(ops), next+diffContext+1)
		}
		writeHunk(&b, ops, lo, hi)
		start = hi
	}
	return b.String()
}

// diffOps pairs the lines of two texts, keeping the longest common subsequence unchanged.
func diffOps(a, b []string) []diffOp {
	if len(a)*len(b) > maxDiffCells {
		return replacementOps(a, b)
	}
	table := lcsTable(a, b)
	ops := make([]diffOp, 0, len(a)+len(b))
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			ops = append(ops, diffOp{' ', a[i]})
			i++
			j++
		case table[i+1][j] >= table[i][j+1]:
			ops = append(ops, diffOp{'-', a[i]})
			i++
		default:
			ops = append(ops, diffOp{'+', b[j]})
			j++
		}
	}
	for ; i < len(a); i++ {
		ops = append(ops, diffOp{'-', a[i]})
	}
	for ; j < len(b); j++ {
		ops = append(ops, diffOp{'+', b[j]})
	}
	return ops
}

// lcsTable is the length of the longest common subsequence of every suffix pair.
func lcsTable(a, b []string) [][]int32 {
	table := make([][]int32, len(a)+1)
	for i := range table {
		table[i] = make([]int32, len(b)+1)
	}
	for i := len(a) - 1; i >= 0; i-- {
		for j := len(b) - 1; j >= 0; j-- {
			if a[i] == b[j] {
				table[i][j] = table[i+1][j+1] + 1
				continue
			}
			table[i][j] = max(table[i+1][j], table[i][j+1])
		}
	}
	return table
}

// replacementOps is the bounded fallback: every old line removed, every new line added.
func replacementOps(a, b []string) []diffOp {
	ops := make([]diffOp, 0, len(a)+len(b))
	for _, line := range a {
		ops = append(ops, diffOp{'-', line})
	}
	for _, line := range b {
		ops = append(ops, diffOp{'+', line})
	}
	return ops
}

// splitLines splits text after each newline, keeping the terminators, as difflib does.
func splitLines(text string) []string {
	var lines []string
	for len(text) > 0 {
		at := strings.IndexByte(text, '\n')
		if at < 0 {
			lines = append(lines, text)
			break
		}
		lines = append(lines, text[:at+1])
		text = text[at+1:]
	}
	return lines
}

// nextChange returns the first changed line at or after from, or -1.
func nextChange(ops []diffOp, from int) int {
	for i := from; i < len(ops); i++ {
		if ops[i].kind != ' ' {
			return i
		}
	}
	return -1
}

// writeHunk writes the ops in [lo, hi) with their line ranges.
func writeHunk(b *strings.Builder, ops []diffOp, lo, hi int) {
	oldStart, newStart := 1, 1
	for _, op := range ops[:lo] {
		if op.kind != '+' {
			oldStart++
		}
		if op.kind != '-' {
			newStart++
		}
	}
	oldCount, newCount := 0, 0
	for _, op := range ops[lo:hi] {
		if op.kind != '+' {
			oldCount++
		}
		if op.kind != '-' {
			newCount++
		}
	}
	fmt.Fprintf(b, "@@ -%s +%s @@\n", formatRange(oldStart, oldCount), formatRange(newStart, newCount))
	for _, op := range ops[lo:hi] {
		b.WriteByte(op.kind)
		b.WriteString(op.line)
		if !strings.HasSuffix(op.line, "\n") {
			b.WriteByte('\n')
		}
	}
}

// formatRange renders one side of a hunk header the way difflib does: a single line omits the
// count, and an empty side names the line before it.
func formatRange(start, count int) string {
	switch count {
	case 1:
		return strconv.Itoa(start)
	case 0:
		return strconv.Itoa(start-1) + ",0"
	default:
		return strconv.Itoa(start) + "," + strconv.Itoa(count)
	}
}
