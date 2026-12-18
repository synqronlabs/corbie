// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package httpcall

import (
	"errors"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxLoggedErrorBytes bounds an error description written to an operator log.
const MaxLoggedErrorBytes = 512

// redacted replaces a part of an endpoint URL in a logged error.
const redacted = "[redacted]"

// minRedactedValueBytes is the shortest query value redacted on its own. A shorter value cannot
// hold a usable secret, and replacing it everywhere would garble the rest of the message.
const minRedactedValueBytes = 4

// RedactError describes err for an operator log about a call to target. An endpoint URL can carry
// credentials in its userinfo, path, or query, and a script's query parameters can carry message
// data, so the URL a *url.Error embeds is reduced to its scheme and host, and any other occurrence
// of those parts of target is replaced. target may be nil when the URL could not be parsed; then
// only the URL a *url.Error embeds is removed. The result is valid UTF-8 of at most
// MaxLoggedErrorBytes.
func RedactError(err error, target *url.URL) string {
	if err == nil {
		return ""
	}
	message := err.Error()
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		message = redactURLError(message, urlErr)
	}
	if target != nil {
		message = replaceAll(message, urlSecrets(target))
	}
	return bound(message)
}

// RedactURL is the scheme and host of rawURL, which is all of an endpoint URL an operator log
// shows. It is empty when rawURL cannot be parsed.
func RedactURL(rawURL string) string {
	target, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return hostOnly(target)
}

// redactURLError replaces the URL urlErr embeds in message; an unparsable one is dropped whole.
func redactURLError(message string, urlErr *url.Error) string {
	replacement := RedactURL(urlErr.URL)
	if replacement == "" {
		replacement = redacted
	}
	if urlErr.Op == "parse" {
		// A parse error's own cause is the useful part; keep it without the input.
		return "parse " + strconv.Quote(replacement) + ": " + errorText(urlErr.Err)
	}
	message = strings.ReplaceAll(message, strconv.Quote(urlErr.URL), strconv.Quote(replacement))
	if urlErr.URL != "" {
		message = strings.ReplaceAll(message, urlErr.URL, replacement)
	}
	return message
}

// urlSecrets lists the parts of target that may be secret.
func urlSecrets(target *url.URL) []string {
	secrets := []string{target.String(), target.RawQuery, target.Fragment, target.EscapedFragment()}
	if target.User != nil {
		secrets = append(secrets, target.User.String(), target.User.Username())
		if password, ok := target.User.Password(); ok {
			secrets = append(secrets, password)
		}
	}
	if path := target.EscapedPath(); path != "" && path != "/" {
		secrets = append(secrets, path, target.Path)
	}
	for _, values := range target.Query() {
		for _, value := range values {
			if len(value) >= minRedactedValueBytes {
				secrets = append(secrets, value, url.QueryEscape(value))
			}
		}
	}
	return secrets
}

// replaceAll replaces every non-empty secret in message, longest first, so that a part is never
// replaced inside a longer one that is replaced later.
func replaceAll(message string, secrets []string) string {
	sort.SliceStable(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, secret := range secrets {
		if secret != "" {
			message = strings.ReplaceAll(message, secret, redacted)
		}
	}
	return message
}

// hostOnly is target's scheme and host, without userinfo, path, query, or fragment.
func hostOnly(target *url.URL) string {
	if target.Host == "" {
		return ""
	}
	return (&url.URL{Scheme: target.Scheme, Host: target.Host}).String()
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// bound cuts message to MaxLoggedErrorBytes without splitting a UTF-8 sequence.
func bound(message string) string {
	message = strings.ToValidUTF8(message, "\uFFFD")
	if len(message) <= MaxLoggedErrorBytes {
		return message
	}
	cut := MaxLoggedErrorBytes
	for cut > 0 && !utf8.RuneStart(message[cut]) {
		cut--
	}
	return message[:cut]
}
