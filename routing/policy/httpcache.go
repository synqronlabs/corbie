// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"crypto/sha256"
	"encoding/binary"
	"sort"
	"strconv"
	"sync"

	"uuid"
)

// HTTPCache shares corbie.http responses between the invocations of one
// transaction. An MTA message for several recipients on one listener runs the
// same revision once per recipient, and a script that asks its classifier
// about the message makes the same call each time; the cache answers repeats
// from the first response, so the endpoint is called once and later
// recipients do not spend routing budget waiting for it.
//
// Entries are keyed by revision and the full request (method, endpoint,
// headers, query, and body), so different listeners or revisions never share
// a response. Every result the HTTP caller returns is cached, including
// transport errors, timeouts, and local refusals such as an invalid method or
// header, an unavailable endpoint, an open circuit, or the concurrency limit,
// so every recipient sees the same answer. Only a call refused before reaching
// the caller because the invocation budget is exhausted is not cached. A cache
// lives for one transaction; create it with NewHTTPCache.
type HTTPCache struct {
	mu      sync.Mutex
	entries map[httpCacheKey]HTTPResponse
}

type httpCacheKey struct {
	revisionID uuid.UUID
	request    [sha256.Size]byte
}

// NewHTTPCache returns an empty transaction-scoped corbie.http cache.
func NewHTTPCache() *HTTPCache {
	return &HTTPCache{entries: make(map[httpCacheKey]HTTPResponse)}
}

func (c *HTTPCache) get(key httpCacheKey) (HTTPResponse, bool) {
	if c == nil {
		return HTTPResponse{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	response, ok := c.entries[key]
	return response, ok
}

func (c *HTTPCache) put(key httpCacheKey, response HTTPResponse) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries[key] = response
}

// httpRequestKey identifies a request by a digest of its canonical form.
// Fields are length-prefixed so no two distinct requests share an encoding.
func httpRequestKey(revisionID uuid.UUID, request HTTPRequest) httpCacheKey {
	digest := sha256.New()
	write := func(value string) {
		digest.Write(binary.AppendUvarint(nil, uint64(len(value))))
		digest.Write([]byte(value))
	}
	writeMap := func(values map[string]string) {
		names := make([]string, 0, len(values))
		for name := range values {
			names = append(names, name)
		}
		sort.Strings(names)
		write(strconv.Itoa(len(names)))
		for _, name := range names {
			write(name)
			write(values[name])
		}
	}
	write(request.Endpoint)
	write(request.Method)
	writeMap(request.Headers)
	writeMap(request.Query)
	write(string(request.Body))
	key := httpCacheKey{revisionID: revisionID}
	digest.Sum(key.request[:0])
	return key
}
