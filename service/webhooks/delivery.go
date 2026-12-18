// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package webhooks

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"corbie.sh/routing/httpcall"
)

const (
	// requestTimeout bounds one delivery attempt, connection included.
	requestTimeout = 15 * time.Second
	// maxResponseBytes is how much of a response is read before it is discarded.
	maxResponseBytes = 64 << 10
	// EventHeader names the event kind: accepted, attempt, or fault.
	EventHeader = "X-Corbie-Event"
	// userAgent identifies deliveries in a receiver's logs.
	userAgent = "Corbie-Webhooks/1"
)

// retrySchedule is the delay before each redelivery, by attempt; the last applies from then on.
// Delivery stops when the stream's 24-hour retention removes the event.
var retrySchedule = []time.Duration{
	10 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour,
}

// maxRetryAfter caps the delay an endpoint can ask for with Retry-After.
const maxRetryAfter = time.Hour

// event is one notification as it is delivered.
type event struct {
	id         string
	kind       string
	listenerID string
	body       []byte
}

// result is the outcome of one attempt: delivered, or when to try again and why not. reason is
// short and stable (it labels metrics); cause is the underlying error for the operator log, with
// the endpoint URL redacted and its length bounded, or empty.
type result struct {
	delivered  bool
	status     int
	retryAfter time.Duration
	reason     string
	cause      string
	// local marks a failure on Corbie's side, before the receiver was reached: the span records
	// it as an error. A receiver's refusal or an unreachable receiver is an attribute only.
	local bool
}

// retryDelay is the delay before redelivering an event that has been attempted attempts times.
func retryDelay(attempts uint64) time.Duration {
	switch {
	case attempts <= 1:
		return retrySchedule[0]
	case attempts > uint64(len(retrySchedule)):
		return retrySchedule[len(retrySchedule)-1]
	default:
		return retrySchedule[attempts-1]
	}
}

// post sends ev to target once.
func post(ctx context.Context, client *http.Client, target endpoint, ev event, now time.Time) result {
	ctx, cancel := context.WithTimeout(ctx, requestTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.url, bytes.NewReader(ev.body))
	if err != nil {
		return result{reason: "invalid endpoint url", cause: httpcall.RedactError(err, nil), local: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set(EventHeader, ev.kind)
	req.Header.Set(httpcall.ListenerHeader, ev.listenerID)
	if reason, err := authenticate(req, target, ev, now); err != nil {
		return result{reason: reason, cause: httpcall.RedactError(err, req.URL), local: true}
	}
	resp, err := client.Do(req)
	if err != nil {
		reason := "transport error"
		if ctx.Err() != nil {
			reason = "timeout"
		}
		return result{reason: reason, cause: httpcall.RedactError(err, req.URL)}
	}
	defer func() { _ = resp.Body.Close() }()
	_, readErr := io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		// The receiver accepted the event; a response it did not finish sending changes nothing.
		return result{delivered: true, status: resp.StatusCode}
	}
	return refused(resp, readErr, req.URL, now)
}

// refused is the result of a non-2xx response. The cause notes a response body that could not be
// read and a Retry-After that could not be parsed, without the header's value.
func refused(resp *http.Response, readErr error, target *url.URL, now time.Time) result {
	res := result{status: resp.StatusCode, reason: "status " + strconv.Itoa(resp.StatusCode)}
	var causes []string
	if readErr != nil {
		causes = append(causes, "read response body: "+httpcall.RedactError(readErr, target))
	}
	retryAfter, ok := parseRetryAfter(resp.Header.Get("Retry-After"), now)
	if !ok {
		causes = append(causes, "Retry-After is neither seconds nor an HTTP date; using the retry schedule")
	}
	res.retryAfter = retryAfter
	res.cause = strings.Join(causes, "; ")
	return res
}

// authenticate signs the request with the endpoint's secret, or sets its stored credential in
// place of the signature. The request ID is the event's, the same on every retry. On failure it
// returns the stable reason and the cause, which names a credential header but never its value.
func authenticate(req *http.Request, target endpoint, ev event, now time.Time) (string, error) {
	if target.credentialHeader != "" {
		if err := httpcall.ValidateCredentialHeader(target.credentialHeader, target.credentialValue); err != nil {
			return "endpoint credential is invalid", err
		}
		req.Header.Set(httpcall.RequestIDHeader, ev.id)
		req.Header.Set(target.credentialHeader, target.credentialValue)
		return "", nil
	}
	if err := httpcall.Sign(req, ev.body, ev.id, target.signingKID, target.secret, now); err != nil {
		return "request could not be signed", err
	}
	return "", nil
}

// parseRetryAfter reads a Retry-After in seconds or as an HTTP date, capped at maxRetryAfter. It
// returns zero when there is none, and zero and false when value is neither form.
func parseRetryAfter(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, true
	}
	var delay time.Duration
	if seconds, err := strconv.Atoi(value); err == nil {
		delay = time.Duration(seconds) * time.Second
	} else if at, err := http.ParseTime(value); err == nil {
		delay = at.Sub(now)
	} else {
		return 0, false
	}
	return min(max(delay, 0), maxRetryAfter), true
}
