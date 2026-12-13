// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"path"
	"strings"
)

// globMatch matches a slash-separated path against a glob in which "**" stands for any number of
// whole path segments and every other segment follows path.Match.
func globMatch(glob, name string) (bool, error) {
	// Validate every segment up front so a bad pattern is reported even when it is never reached.
	for _, seg := range strings.Split(glob, "/") {
		if seg == "**" {
			continue
		}
		if _, err := path.Match(seg, ""); err != nil {
			return false, err
		}
	}
	return matchSegments(strings.Split(glob, "/"), strings.Split(name, "/")), nil
}

func matchSegments(glob, name []string) bool {
	for len(glob) > 0 {
		if glob[0] == "**" {
			for i := 0; i <= len(name); i++ {
				if matchSegments(glob[1:], name[i:]) {
					return true
				}
			}
			return false
		}
		if len(name) == 0 {
			return false
		}
		if ok, _ := path.Match(glob[0], name[0]); !ok {
			return false
		}
		glob, name = glob[1:], name[1:]
	}
	return len(name) == 0
}
