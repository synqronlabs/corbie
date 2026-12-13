// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package objectkey

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// MaxBytes bounds a bucket-relative object key.
const MaxBytes = 1024

// Validate rejects empty, non-UTF8, oversized, absolute, or
// non-.eml keys, plus control characters and empty/dot path segments.
func Validate(key string) error {
	if key == "" {
		return fmt.Errorf("object_key must not be empty")
	}
	if key != strings.TrimSpace(key) {
		return fmt.Errorf("object_key must not have leading or trailing whitespace")
	}
	if !utf8.ValidString(key) {
		return fmt.Errorf("object_key must be valid UTF-8")
	}
	if len(key) > MaxBytes {
		return fmt.Errorf("object_key exceeds %d bytes", MaxBytes)
	}
	if strings.HasPrefix(key, "/") {
		return fmt.Errorf("object_key must be bucket-relative")
	}
	if strings.Contains(key, `\`) {
		return fmt.Errorf("object_key must use / as the path separator")
	}
	if !strings.HasSuffix(key, ".eml") {
		return fmt.Errorf("object_key must end with .eml")
	}
	for _, r := range key {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("object_key must not contain control characters")
		}
	}
	for segment := range strings.SplitSeq(key, "/") {
		switch segment {
		case "", ".", "..":
			return fmt.Errorf("object_key must not contain empty, ., or .. path segments")
		}
	}
	return nil
}
