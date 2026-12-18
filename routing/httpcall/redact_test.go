// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package httpcall

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRedactErrorKeepsOnlyTheHostOfTheURL(t *testing.T) {
	target, err := url.Parse("https://user:hunter22@hooks.example:8443/services/T0/B0/tok3nPath?api_key=s3cretvalue&q=a+b#frag1")
	if err != nil {
		t.Fatal(err)
	}
	cause := &url.Error{Op: "Post", URL: target.String(), Err: errors.New("dial tcp 192.0.2.1:8443: connect: connection refused")}

	got := RedactError(cause, target)

	want := `Post "https://hooks.example:8443": dial tcp 192.0.2.1:8443: connect: connection refused`
	if got != want {
		t.Fatalf("RedactError = %q, want %q", got, want)
	}
}

func TestRedactErrorReplacesURLPartsOutsideAURLError(t *testing.T) {
	target, _ := url.Parse("https://user:hunter22@hooks.example/tok3nPath?api_key=s3cretvalue")
	got := RedactError(errors.New("upstream said hunter22 s3cretvalue /tok3nPath"), target)
	for _, secret := range []string{"hunter22", "s3cretvalue", "tok3nPath"} {
		if strings.Contains(got, secret) {
			t.Fatalf("RedactError = %q, contains %q", got, secret)
		}
	}
}

func TestRedactErrorDropsAnUnparsableURL(t *testing.T) {
	err := &url.Error{Op: "parse", URL: "https://user:pa ss@exa mple/?token=abcdef", Err: errors.New(`invalid character " " in host name`)}
	got := RedactError(err, nil)
	if strings.Contains(got, "pa ss") || strings.Contains(got, "abcdef") || !strings.HasPrefix(got, `parse "[redacted]": `) {
		t.Fatalf("RedactError = %q", got)
	}
}

func TestRedactErrorIsBounded(t *testing.T) {
	got := RedactError(errors.New(strings.Repeat("é", MaxLoggedErrorBytes)), nil)
	if len(got) > MaxLoggedErrorBytes || !utf8.ValidString(got) {
		t.Fatalf("RedactError returned %d bytes, valid UTF-8 %v", len(got), utf8.ValidString(got))
	}
	if RedactError(nil, nil) != "" {
		t.Fatal("a nil error is described as empty")
	}
}

func TestRedactURL(t *testing.T) {
	if got := RedactURL("https://u:p@hooks.example/x?k=v"); got != "https://hooks.example" {
		t.Fatalf("RedactURL = %q", got)
	}
	if got := RedactURL("://bad"); got != "" {
		t.Fatalf("RedactURL = %q", got)
	}
}
