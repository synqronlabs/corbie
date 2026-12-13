// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package dnsname validates the public DNS names Corbie stores as workspace configuration: sending
// domains, inbound-route domains, and analytics recipient filters.
package dnsname

import (
	"fmt"
	"net"
	"strings"
)

// Error is a name that is not a public DNS name. Detail names the field and the rule it broke, so a
// resource can turn it into its own problem response.
type Error struct{ Detail string }

// Error implements the error interface.
func (e *Error) Error() string { return e.Detail }

// Normalize lowercases a public DNS name and drops its trailing dot. field is the API field name
// the detail should use, for example "domain_name" or "recipient_domain".
func Normalize(field, name string) (string, error) {
	name = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".")
	switch {
	case name == "":
		return "", invalid(field, "is required")
	case name == "localhost":
		return "", invalid(field, "must be a public DNS name")
	case strings.Contains(name, "*"):
		return "", invalid(field, "must not be a wildcard")
	case len(name) > 253:
		return "", invalid(field, "must be 253 characters or fewer")
	case net.ParseIP(name) != nil:
		return "", invalid(field, "must not be an IP address")
	}
	labels := strings.Split(name, ".")
	if len(labels) < 2 {
		return "", invalid(field, "must contain at least two labels")
	}
	for _, label := range labels {
		if detail := labelProblem(field, label); detail != "" {
			return "", &Error{Detail: detail}
		}
	}
	return name, nil
}

func invalid(field, rule string) error {
	return &Error{Detail: fmt.Sprintf("%s %s", field, rule)}
}

// labelProblem says what is wrong with one label of a domain name, or nothing.
func labelProblem(field, label string) string {
	if label == "" {
		return field + " must not contain empty labels"
	}
	if len(label) > 63 {
		return field + " labels must be 63 characters or fewer"
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return field + " labels must not start or end with '-'"
	}
	for _, r := range label {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return field + " labels may only contain letters, digits, and '-'"
		}
	}
	return ""
}
