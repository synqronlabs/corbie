// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package tlspolicy resolves the two recipient-published TLS policies SMTP delivery applies:
// MTA-STS (RFC 8461) and DANE for SMTP (RFC 7672). It fetches and caches MTA-STS policies over
// HTTPS and reads TLSA records through a DNS resolver, requiring the resolver's authenticated-data
// bit before it trusts a record.
package tlspolicy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/miekg/dns"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/propagation"

	"corbie.sh/httpguard"
)

// Mode is an MTA-STS policy's mode.
type Mode string

// MTA-STS modes (RFC 8461 section 3.2).
const (
	ModeNone    Mode = "none"
	ModeTesting Mode = "testing"
	ModeEnforce Mode = "enforce"
)

// Policy is one domain's parsed MTA-STS policy.
type Policy struct {
	Mode   Mode
	MX     map[string]struct{}
	MaxAge time.Duration
}

// Allows reports whether a host is one of the policy's MX hosts.
func (p Policy) Allows(host string) bool {
	_, ok := p.MX[strings.ToLower(strings.TrimSuffix(host, "."))]
	return ok
}

// Record is one TLSA record's RDATA (RFC 6698).
type Record struct {
	Usage       uint8
	Selector    uint8
	Matching    uint8
	Certificate []byte
}

var (
	// ErrNoMatchingTLSA is a certificate no TLSA record matches.
	ErrNoMatchingTLSA = errors.New("tlspolicy: certificate does not match any TLSA record")
	// ErrUnsupportedTLSA is a TLSA record set with only usages this implementation cannot check.
	ErrUnsupportedTLSA = errors.New("tlspolicy: TLSA records use an unsupported usage")
	// ErrDNSSECUnvalidated is a TLSA answer the resolver did not authenticate. Treating it as
	// trusted would let an off-path attacker strip DANE, so the delivery must defer instead.
	ErrDNSSECUnvalidated = errors.New("tlspolicy: TLSA answer is not DNSSEC authenticated")
)

// cacheTTL bounds how long a fetched policy is reused, even when its max_age is longer.
const cacheTTL = 24 * time.Hour

// negativeTTL is how long a domain with no MTA-STS policy is remembered.
const negativeTTL = 5 * time.Minute

// maxPolicyBytes bounds the policy document read from a recipient.
const maxPolicyBytes = 64 << 10

// Options are what a Client is built from. Zero fields take production defaults.
type Options struct {
	// Resolver is the DNS server address. Empty reads /etc/resolv.conf.
	Resolver string
	// HTTP fetches policies. Nil uses a client that dials only public addresses, ignores proxy
	// settings, and follows no redirect (RFC 8461 section 3.3), with a five-second timeout.
	HTTP *http.Client
	// AllowPrivate lets the default HTTP client fetch from non-public addresses. Development and
	// local only.
	AllowPrivate bool
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// Client fetches MTA-STS policies and reads TLSA records. It is safe for concurrent use.
type Client struct {
	dns      *dns.Client
	resolver string
	http     *http.Client
	now      func() time.Time

	mu        sync.Mutex
	cache     map[string]cacheEntry
	daneCache map[string]daneEntry
}

type cacheEntry struct {
	policy  Policy
	found   bool
	expires time.Time
}

type daneEntry struct {
	records []Record
	found   bool
	expires time.Time
}

// New returns a Client that reads the system resolver configuration. allowPrivate lets it fetch
// policies from non-public addresses, for development and local only.
func New(allowPrivate bool) (*Client, error) {
	resolver, err := systemResolver()
	if err != nil {
		return nil, err
	}
	return NewWith(Options{Resolver: resolver, AllowPrivate: allowPrivate}), nil
}

// NewWith returns a Client from the given options, filling in defaults.
func NewWith(opts Options) *Client {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.HTTP == nil {
		opts.HTTP = newPolicyHTTPClient(opts.AllowPrivate)
	}
	return &Client{
		dns:       &dns.Client{Timeout: 5 * time.Second},
		resolver:  opts.Resolver,
		http:      opts.HTTP,
		now:       opts.Now,
		cache:     make(map[string]cacheEntry),
		daneCache: make(map[string]daneEntry),
	}
}

// fetchTimeout bounds one policy fetch, connection included.
const fetchTimeout = 5 * time.Second

// newPolicyHTTPClient returns the client that fetches policies. A policy host is named by whoever
// controls the recipient domain, so the client dials only public addresses unless allowPrivate,
// never uses a proxy from the environment, and treats a redirect as a failed fetch, as RFC 8461
// section 3.3 requires.
func newPolicyHTTPClient(allowPrivate bool) *http.Client {
	return policyHTTPClient(newPolicyTransport(allowPrivate))
}

// policyHTTPClient wraps transport in a client that times out, refuses redirects, and records a
// client span for each fetch. The trace context is not sent: the policy host is a third party's.
func policyHTTPClient(transport *http.Transport) *http.Client {
	return &http.Client{
		Timeout: fetchTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: otelhttp.NewTransport(transport,
			otelhttp.WithPropagators(propagation.NewCompositeTextMapPropagator())),
	}
}

// newPolicyTransport dials only public addresses unless allowPrivate and ignores proxy settings.
func newPolicyTransport(allowPrivate bool) *http.Transport {
	dialer := httpguard.SafeDialer{
		Context:      "mta-sts policy",
		AllowPrivate: allowPrivate,
		Resolver:     net.DefaultResolver,
		Dialer:       net.Dialer{Timeout: fetchTimeout},
	}
	return &http.Transport{
		Proxy:               nil,
		DialContext:         dialer.DialContext,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        16,
		IdleConnTimeout:     30 * time.Second,
		TLSHandshakeTimeout: fetchTimeout,
	}
}

// MTASTS returns the domain's policy. found is false when the domain publishes none.
func (c *Client) MTASTS(ctx context.Context, domain string) (Policy, bool, error) {
	domain = strings.ToLower(strings.TrimSuffix(domain, "."))
	if domain == "" {
		return Policy{}, false, errors.New("tlspolicy: empty domain")
	}
	if policy, found, ok := c.cached(domain); ok {
		return policy, found, nil
	}
	found, err := c.policyPublished(ctx, domain)
	if err != nil {
		return Policy{}, false, err
	}
	if !found {
		c.store(domain, Policy{}, false, negativeTTL)
		return Policy{}, false, nil
	}
	policy, err := c.fetchPolicy(ctx, domain)
	if err != nil {
		return Policy{}, false, err
	}
	ttl := policy.MaxAge
	if ttl <= 0 || ttl > cacheTTL {
		ttl = cacheTTL
	}
	c.store(domain, policy, true, ttl)
	return policy, true, nil
}

func (c *Client) cached(domain string) (Policy, bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.cache[domain]
	if !ok || !c.now().Before(entry.expires) {
		return Policy{}, false, false
	}
	return entry.policy, entry.found, true
}

func (c *Client) store(domain string, policy Policy, found bool, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cache[domain] = cacheEntry{policy: policy, found: found, expires: c.now().Add(ttl)}
}

// policyPublished reads the _mta-sts TXT record, which announces that a policy exists
// (RFC 8461 section 3.1). The record's id is not part of the policy document.
func (c *Client) policyPublished(ctx context.Context, domain string) (bool, error) {
	reply, err := c.query(ctx, "_mta-sts."+domain, dns.TypeTXT)
	if err != nil {
		return false, err
	}
	for _, record := range reply.Answer {
		txt, ok := record.(*dns.TXT)
		if !ok {
			continue
		}
		value := strings.Join(txt.Txt, "")
		fields := strings.Fields(value)
		if len(fields) == 2 && strings.EqualFold(strings.TrimSuffix(fields[0], ";"), "v=STSv1") && strings.HasPrefix(strings.ToLower(fields[1]), "id=") {
			return true, nil
		}
	}
	return false, nil
}

// fetchPolicy retrieves and parses the well-known policy document.
func (c *Client) fetchPolicy(ctx context.Context, domain string) (Policy, error) {
	url := "https://mta-sts." + domain + "/.well-known/mta-sts.txt"
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return Policy{}, fmt.Errorf("tlspolicy: build policy request: %w", err)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return Policy{}, fmt.Errorf("tlspolicy: fetch %s: %w", url, err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return Policy{}, fmt.Errorf("tlspolicy: fetch %s: status %s", url, response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxPolicyBytes))
	if err != nil {
		return Policy{}, fmt.Errorf("tlspolicy: read %s: %w", url, err)
	}
	return parsePolicy(body)
}

// parsePolicy reads the key/value policy document.
func parsePolicy(body []byte) (Policy, error) {
	policy := Policy{MX: make(map[string]struct{})}
	var version string
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return Policy{}, fmt.Errorf("tlspolicy: malformed policy line %q", line)
		}
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		switch key {
		case "version":
			version = value
		case "mode":
			policy.Mode = Mode(strings.ToLower(value))
		case "mx":
			policy.MX[strings.ToLower(strings.TrimSuffix(value, "."))] = struct{}{}
		case "max_age":
			seconds, err := strconv.ParseInt(value, 10, 64)
			if err != nil || seconds < 0 {
				return Policy{}, fmt.Errorf("tlspolicy: invalid max_age %q", value)
			}
			policy.MaxAge = time.Duration(seconds) * time.Second
		}
	}
	if !strings.EqualFold(version, "STSv1") {
		return Policy{}, errors.New("tlspolicy: policy version is not STSv1")
	}
	switch policy.Mode {
	case ModeEnforce, ModeTesting, ModeNone:
	default:
		return Policy{}, fmt.Errorf("tlspolicy: unknown policy mode %q", policy.Mode)
	}
	return policy, nil
}

// DANE returns the TLSA records for host:port. found is false when none exist.
func (c *Client) DANE(ctx context.Context, host string, port int) ([]Record, bool, error) {
	name := fmt.Sprintf("_%d._tcp.%s", port, strings.TrimSuffix(host, "."))
	if records, found, ok := c.cachedDANE(name); ok {
		return records, found, nil
	}
	reply, err := c.query(ctx, name, dns.TypeTLSA)
	if err != nil {
		return nil, false, err
	}
	records := parseTLSA(reply.Answer)
	if len(records) == 0 {
		c.storeDANE(name, nil, false)
		return nil, false, nil
	}
	if !reply.AuthenticatedData {
		return nil, true, ErrDNSSECUnvalidated
	}
	c.storeDANE(name, records, true)
	return records, true, nil
}

func (c *Client) cachedDANE(name string) ([]Record, bool, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.daneCache[name]
	if !ok || !c.now().Before(entry.expires) {
		return nil, false, false
	}
	return entry.records, entry.found, true
}

func (c *Client) storeDANE(name string, records []Record, found bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.daneCache[name] = daneEntry{records: records, found: found, expires: c.now().Add(negativeTTL)}
}

// parseTLSA reads TLSA answers.
func parseTLSA(answers []dns.RR) []Record {
	records := make([]Record, 0, len(answers))
	for _, answer := range answers {
		tlsa, ok := answer.(*dns.TLSA)
		if !ok {
			continue
		}
		data, err := hex.DecodeString(tlsa.Certificate)
		if err != nil {
			continue
		}
		records = append(records, Record{
			Usage: tlsa.Usage, Selector: tlsa.Selector, Matching: tlsa.MatchingType, Certificate: data,
		})
	}
	return records
}

// query sends one DNS question with DO set, retrying over TCP when truncated.
func (c *Client) query(ctx context.Context, name string, qtype uint16) (*dns.Msg, error) {
	if c.resolver == "" {
		return nil, errors.New("tlspolicy: no DNS resolver configured")
	}
	message := new(dns.Msg)
	message.SetQuestion(dns.Fqdn(name), qtype)
	message.SetEdns0(4096, true)
	reply, _, err := c.dns.ExchangeContext(ctx, message, c.resolver)
	if err != nil {
		return nil, fmt.Errorf("tlspolicy: query %s: %w", name, err)
	}
	if reply.Truncated {
		tcp := &dns.Client{Timeout: c.dns.Timeout, Net: "tcp"}
		reply, _, err = tcp.ExchangeContext(ctx, message, c.resolver)
		if err != nil || reply == nil {
			return nil, fmt.Errorf("tlspolicy: retry %s over TCP: %w", name, err)
		}
	}
	if reply.Rcode != dns.RcodeSuccess && reply.Rcode != dns.RcodeNameError {
		return nil, fmt.Errorf("tlspolicy: query %s: %s", name, dns.RcodeToString[reply.Rcode])
	}
	return reply, nil
}

// Verify checks a certificate chain against DANE-EE records (usage 3), the profile SMTP DANE
// uses. PKIX-EE and trust-anchor records are refused rather than partly checked.
func Verify(records []Record, state tls.ConnectionState) error {
	if len(state.PeerCertificates) == 0 {
		return errors.New("tlspolicy: peer presented no certificate")
	}
	leaf := state.PeerCertificates[0]
	usable := false
	for _, record := range records {
		if record.Usage != 3 {
			continue
		}
		usable = true
		var data []byte
		switch record.Selector {
		case 0:
			data = leaf.Raw
		case 1:
			data = leaf.RawSubjectPublicKeyInfo
		default:
			continue
		}
		if matches(data, record) {
			return nil
		}
	}
	if !usable {
		return ErrUnsupportedTLSA
	}
	return ErrNoMatchingTLSA
}

// matches compares a certificate selector's bytes with a TLSA record.
func matches(data []byte, record Record) bool {
	switch record.Matching {
	case 0:
		return bytes.Equal(data, record.Certificate)
	case 1:
		sum := sha256.Sum256(data)
		return bytes.Equal(sum[:], record.Certificate)
	case 2:
		sum := sha512.Sum512(data)
		return bytes.Equal(sum[:], record.Certificate)
	default:
		return false
	}
}

// NeedsInsecureSkipVerify reports whether the records include a DANE-EE record, for which the
// PKIX chain is not authoritative and the TLSA match is the verification.
func NeedsInsecureSkipVerify(records []Record) bool {
	for _, record := range records {
		if record.Usage == 3 {
			return true
		}
	}
	return false
}

// systemResolver reads the first nameserver from /etc/resolv.conf.
func systemResolver() (string, error) {
	config, err := dns.ClientConfigFromFile("/etc/resolv.conf")
	if err != nil {
		return "", fmt.Errorf("tlspolicy: read resolver configuration: %w", err)
	}
	if len(config.Servers) == 0 {
		return "", errors.New("tlspolicy: resolver configuration has no nameserver")
	}
	return net.JoinHostPort(config.Servers[0], config.Port), nil
}
