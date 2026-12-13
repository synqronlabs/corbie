// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	db "corbie.sh/store/postgres/gen"
)

func TestUnifiedDiffMarksChangedLines(t *testing.T) {
	diff := unifiedDiff("one\ntwo\nthree\n", "one\nTWO\nthree\n", "revision 1", "revision 2")

	assert.Contains(t, diff, "--- revision 1")
	assert.Contains(t, diff, "+++ revision 2")
	assert.Contains(t, diff, "-two\n")
	assert.Contains(t, diff, "+TWO\n")
	assert.Contains(t, diff, " one\n")
	assert.Contains(t, diff, " three\n")
}

func TestUnifiedDiffOfAnUnchangedSourceHasOnlyAHeader(t *testing.T) {
	diff := unifiedDiff("same\n", "same\n", "revision 1", "revision 2")
	assert.Equal(t, "--- revision 1\n+++ revision 2\n", diff)
}

// Removing a script shows every line as removed, which is what the unpublish audit records.
func TestUnifiedDiffOfARemovedSource(t *testing.T) {
	diff := unifiedDiff("function handle(mail, corbie)\nend\n", "", "revision 3", "(none)")
	assert.Contains(t, diff, "-function handle(mail, corbie)")
	assert.Contains(t, diff, "-end")
}

func TestAuditDiffTruncatesABoundedRecord(t *testing.T) {
	previous := db.ListenerScript{Revision: 1, Source: strings.Repeat("a line of source\n", 10_000)}
	target := db.ListenerScript{Revision: 2}

	diff, truncated := auditDiff(previous, target)
	assert.True(t, truncated)
	assert.Len(t, diff, maxAuditDiffBytes)
}

func TestAuditDiffKeepsASmallChangeWhole(t *testing.T) {
	previous := db.ListenerScript{Revision: 1, Source: "one\n"}
	target := db.ListenerScript{Revision: 2, Source: "two\n"}

	diff, truncated := auditDiff(previous, target)
	require.False(t, truncated)
	assert.Contains(t, diff, "-one")
	assert.Contains(t, diff, "+two")
}
