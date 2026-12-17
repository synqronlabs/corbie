// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"fmt"
	"strconv"
	"strings"
)

// checkHTTPArguments checks a literal corbie.http timeout_ms option. Runtime
// values above the maximum stay clamped for already-published revisions; a
// new literal above the maximum is refused at save, publish, and simulation.
func checkHTTPArguments(args []token, report *Report) {
	maxMillis := MaxHTTPTimeout.Milliseconds()
	for j := 0; j+2 < len(args); j++ {
		if args[j].kind != tokName || args[j].text != "timeout_ms" {
			continue
		}
		if args[j+1].kind != tokSymbol || args[j+1].text != "=" {
			continue
		}
		value := args[j+2]
		millis, ok := literalInteger(value)
		if !ok || millis <= maxMillis {
			continue
		}
		report.add(SeverityError, value.line, value.column,
			fmt.Sprintf("corbie.http timeout_ms is %d; the maximum is %d", millis, maxMillis),
			fmt.Sprintf("use a timeout_ms of at most %d", maxMillis))
	}
}

// literalInteger reads a Lua integer literal, ignoring float syntax that the
// runtime treats as the default timeout.
func literalInteger(t token) (int64, bool) {
	if t.kind != tokNumber {
		return 0, false
	}
	text := t.text
	if strings.HasPrefix(text, "0x") || strings.HasPrefix(text, "0X") {
		if strings.ContainsAny(text[2:], ".pP") {
			return 0, false
		}
		value, err := strconv.ParseInt(text, 0, 64)
		return value, err == nil
	}
	if strings.ContainsAny(text, ".eE") {
		return 0, false
	}
	value, err := strconv.ParseInt(text, 10, 64)
	return value, err == nil
}
