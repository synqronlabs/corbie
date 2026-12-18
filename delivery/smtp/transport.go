// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package smtp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"net/netip"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	ravenclient "github.com/synqronlabs/raven/client"
	ravenmail "github.com/synqronlabs/raven/mail"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/delivery"
	"corbie.sh/delivery/tlspolicy"
	"corbie.sh/httpguard"
	"corbie.sh/telemetry"
)

// DeliveryResult reports one delivery attempt: terminal status, SMTP
// evidence, remote host, and retry hint when deferred.
type DeliveryResult struct {
	Status       DeliveryStatus
	SMTPCode     int
	EnhancedCode string
	Message      string
	RemoteHost   string
	// TLS reports whether the session that sent the message used TLS. It is
	// set for an attempt that failed after the handshake too, so a TLS failure
	// is not mistaken for a plaintext one.
	TLS        bool
	RetryAfter time.Duration
	Reason     DeliveryReason
	Attempts   []DeliveryAttempt
}

// ReachedRemote reports whether any server the task tried produced an SMTP
// reply. A direct-MX task walks the MX list, so the collapsed result can carry
// no reply while an earlier host did answer; either way the sending identity was
// exposed to that destination, so the pool's warmup capacity was fairly spent and the
// attempt history has to be consulted rather than the collapsed code alone.
func (r DeliveryResult) ReachedRemote() bool {
	if r.SMTPCode != 0 {
		return true
	}
	for _, attempt := range r.Attempts {
		if attempt.SMTPCode != 0 {
			return true
		}
	}
	return false
}

// DeliveryAttempt records one attempt against one MX host or relay. A direct-MX
// delivery walks the MX list, so the task's final result alone can hide the
// attempt that actually caused a deferral; the ordered attempts keep that
// history observable.
type DeliveryAttempt struct {
	Host         string
	Status       DeliveryStatus
	Reason       DeliveryReason
	SMTPCode     int
	EnhancedCode string
	Message      string
	// TLS reports whether this attempt's session used TLS.
	TLS bool
}

func attemptFromResult(result DeliveryResult) DeliveryAttempt {
	return DeliveryAttempt{
		Host:         result.RemoteHost,
		Status:       result.Status,
		Reason:       result.Reason,
		SMTPCode:     result.SMTPCode,
		EnhancedCode: result.EnhancedCode,
		Message:      result.Message,
		TLS:          result.TLS,
	}
}

// DeliveryStatus is the terminal outcome of one delivery attempt.
type DeliveryStatus string

// Delivery outcomes: delivered ends the task, deferred retries, failed ends
// it as failed.
const (
	DeliveryStatusDelivered DeliveryStatus = "delivered"
	DeliveryStatusDeferred  DeliveryStatus = "deferred"
	DeliveryStatusFailed    DeliveryStatus = "failed"
)

// Transport delivers one signed message to its target over SMTP.
// Implementations must be safe for concurrent use.
type Transport interface {
	Deliver(ctx context.Context, task *events.SmtpEgressTask, msg Message, source DeliverySource) DeliveryResult
}

// Message is what one delivery sends: the raven envelope, the task's header block, and the stored
// message, which the caller has read to a local file. The file is read from its start for each
// remote host tried.
type Message struct {
	Envelope ravenmail.Envelope
	Headers  string
	Body     *os.File
}

// DeliverySource identifies the bound source address for one delivery,
// used for reputation warmup and per-destination throttling.
type DeliverySource struct {
	PublicAddress string
	BindAddress   string
	// PoolID is the pool the task was fetched from, which a smarthost fetch names.
	PoolID string
}

// RavenTransport delivers via direct MX or smarthost relay with pooled
// connections, per-destination limits, and TLS. Use NewRavenTransport to
// construct; Close drains pooled connections.
type RavenTransport struct {
	cfg        config.Delivery
	resolver   MXResolver
	smarthosts SmarthostResolver
	limits     *DestinationLimiter
	tlsPolicy  TLSPolicy
	tlsConfig  *tls.Config
	logger     *slog.Logger
	mu         sync.Mutex
	rngMu      sync.Mutex
	pools      map[string]*ConnectionPool
	rng        *rand.Rand
	newDialer  func(string, int) *ravenclient.Dialer
}

// TLSPolicy is the recipient-published TLS policy MTA-STS and DANE require. *tlspolicy.Client
// implements it. MTASTS returns a cached unexpired policy itself when a refresh fails; its error
// means no policy could be discovered and none is cached.
type TLSPolicy interface {
	MTASTS(ctx context.Context, domain string) (tlspolicy.Policy, bool, error)
	DANE(ctx context.Context, host string, port int) ([]tlspolicy.Record, bool, error)
}

// MXResolver resolves the MX hosts of a domain and the addresses of a host.
type MXResolver interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

type netMXResolver struct{}

// LookupMX resolves DNS MX records for name using the default resolver.
func (netMXResolver) LookupMX(ctx context.Context, name string) ([]*net.MX, error) {
	return net.DefaultResolver.LookupMX(ctx, name)
}

// LookupNetIP resolves host IP addresses for network using the default resolver.
func (netMXResolver) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	return net.DefaultResolver.LookupNetIP(ctx, network, host)
}

// NewRavenTransport builds a transport with default DNS resolution,
// per-destination limits, and lazy connection pools per dial target.
func NewRavenTransport(cfg config.Delivery, smarthosts SmarthostResolver) *RavenTransport {
	return &RavenTransport{
		cfg:        cfg,
		resolver:   netMXResolver{},
		smarthosts: smarthosts,
		limits:     NewDestinationLimiter(cfg.DestinationDefault),
		pools:      make(map[string]*ConnectionPool),
		rng:        rand.New(rand.NewSource(time.Now().UnixNano())), // #nosec G404 -- MX shuffle only, not security-sensitive
		newDialer:  ravenclient.NewDialer,
		logger:     slog.Default(),
	}
}

// WithLogger sets the logger for delivery decisions the transport makes without returning them,
// such as delivering without MTA-STS after a failed policy lookup. Nil keeps the current logger.
func (t *RavenTransport) WithLogger(logger *slog.Logger) *RavenTransport {
	if logger != nil {
		t.logger = logger
	}
	return t
}

// WithTLSPolicy enables MTA-STS and DANE enforcement through policy. A nil policy leaves both off.
func (t *RavenTransport) WithTLSPolicy(policy TLSPolicy) *RavenTransport {
	t.tlsPolicy = policy
	return t
}

// WithResolver replaces the transport's DNS resolver, for tests that point it at local servers.
func (t *RavenTransport) WithResolver(resolver MXResolver) *RavenTransport {
	t.resolver = resolver
	return t
}

// WithDialer replaces how the transport builds a dialer for a host and port, for tests that
// point it at local servers.
func (t *RavenTransport) WithDialer(newDialer func(host string, port int) *ravenclient.Dialer) *RavenTransport {
	t.newDialer = newDialer
	return t
}

// Deliver routes one message to direct-MX or smarthost delivery per its
// target, returning a terminal result. Unknown targets fail closed.
func (t *RavenTransport) Deliver(ctx context.Context, task *events.SmtpEgressTask, msg Message, source DeliverySource) DeliveryResult {
	switch target := task.GetDeliveryTarget().GetTarget().(type) {
	case *events.SmtpDeliveryTarget_DirectMx:
		return t.deliverDirect(ctx, task, msg, source)
	case *events.SmtpDeliveryTarget_SmarthostRelay:
		return t.deliverSmarthost(ctx, task, target.SmarthostRelay.GetRelayRef(), msg, source)
	default:
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonUnsupportedTarget, Message: "unsupported smtp delivery target"}
	}
}

func (t *RavenTransport) deliverDirect(ctx context.Context, task *events.SmtpEgressTask, msg Message, source DeliverySource) DeliveryResult {
	domain := RecipientDomain(task)
	if domain == "" {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonRecipientDomainEmpty, Message: "recipient domain is empty"}
	}
	mxs, err := t.resolver.LookupMX(ctx, domain)
	if err != nil {
		if isTemporaryDNSError(err) {
			return DeliveryResult{Status: DeliveryStatusDeferred, Reason: ReasonDNSTemporary, Message: err.Error()}
		}
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonDNSFailure, Message: err.Error()}
	}
	if len(mxs) == 0 {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonNoMXRecords, Message: "no MX records"}
	}
	t.sortMX(mxs)
	mtaSTS, enforceTLS := t.mtaSTSPolicy(ctx, domain, mxs)
	if enforceTLS {
		if len(mtaSTS) == 0 {
			return DeliveryResult{Status: DeliveryStatusDeferred, Reason: ReasonMTASTSPolicy, Message: "no MX host matches the recipient's MTA-STS policy"}
		}
		mxs = mtaSTS
	}
	attempts := make([]DeliveryAttempt, 0, len(mxs))
	var last DeliveryResult
	attempt := directAttempt{task: task, msg: msg, source: source, domain: domain, enforceTLS: enforceTLS}
	for _, mx := range mxs {
		result := t.deliverToMX(ctx, attempt, mx)
		attempts = append(attempts, attemptFromResult(result))
		if result.Status == DeliveryStatusDelivered || result.Status == DeliveryStatusFailed {
			result.Attempts = attempts
			return result
		}
		last = result
	}
	if last.Status == "" {
		last = DeliveryResult{Status: DeliveryStatusDeferred, Reason: ReasonDeliveryDeferred, Message: "all MX attempts deferred"}
	}
	last.Attempts = attempts
	return last
}

// directAttempt is the shared state of one direct-MX delivery.
type directAttempt struct {
	task       *events.SmtpEgressTask
	msg        Message
	source     DeliverySource
	domain     string
	enforceTLS bool
}

// deliverToMX makes one attempt against one MX host, applying that host's DANE policy.
func (t *RavenTransport) deliverToMX(ctx context.Context, attempt directAttempt, mx *net.MX) DeliveryResult {
	host := strings.TrimSuffix(mx.Host, ".")
	dane, useDANE, err := t.daneRecords(ctx, host, t.cfg.DirectMXPort)
	if err != nil {
		return DeliveryResult{Status: DeliveryStatusDeferred, RemoteHost: host, Reason: ReasonDANEFailure, Message: err.Error()}
	}
	addresses, err := t.resolveMXAddresses(ctx, host, attempt.source.BindAddress, t.cfg.AllowPrivateDestinations)
	if err != nil {
		return DeliveryResult{Status: mxAddressStatus(err), RemoteHost: host, Reason: mxAddressReason(err), Message: err.Error()}
	}
	reservation, wait := t.limits.Reserve(attempt.source.PublicAddress, attempt.domain, host, time.Now().UTC())
	if wait > 0 {
		return DeliveryResult{Status: DeliveryStatusDeferred, RemoteHost: host, RetryAfter: wait, Reason: ReasonDestinationThrottled, Message: "destination throttle capacity unavailable"}
	}
	requireTLS := attempt.enforceTLS || useDANE
	key := directMXPoolKey(attempt.source.PublicAddress, host, t.cfg.DirectMXPort, addresses) + tlsPoolKey(requireTLS, dane)
	result := t.send(ctx, attempt.task, attempt.msg, dialTarget{
		key: key, host: host, port: t.cfg.DirectMXPort, sourceIP: attempt.source.BindAddress, addresses: addresses,
		requireTLS: requireTLS, dane: dane,
	})
	reservation.Release()
	result.RemoteHost = host
	if cooldown := t.limits.ApplyResult(attempt.source.PublicAddress, attempt.domain, host, result, time.Now().UTC()); cooldown > 0 {
		result.RetryAfter = delivery.MaxDuration(result.RetryAfter, cooldown)
	}
	return result
}

// mxAddressStatus and mxAddressReason classify an MX address resolution failure.
func mxAddressStatus(err error) DeliveryStatus {
	if isTemporaryDNSError(err) {
		return DeliveryStatusDeferred
	}
	return DeliveryStatusFailed
}

func mxAddressReason(err error) DeliveryReason {
	switch {
	case errors.Is(err, errMXNoPublicAddresses):
		return ReasonMXNoPublicAddress
	case errors.Is(err, errMXNoCompatibleAddresses):
		return ReasonMXAddressFamilyUnsupported
	case isTemporaryDNSError(err):
		return ReasonDNSTemporary
	default:
		return ReasonMXAddressFailure
	}
}

func (t *RavenTransport) deliverSmarthost(ctx context.Context, task *events.SmtpEgressTask, relayRef string, msg Message, source DeliverySource) DeliveryResult {
	if t.smarthosts == nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonLocalFailure, Message: "smarthost resolver is not configured"}
	}
	secret, err := t.smarthosts.Resolve(ctx, task, source)
	if errors.Is(err, ErrSmarthostUnavailable) {
		return DeliveryResult{Status: DeliveryStatusDeferred, Reason: ReasonLocalFailure, Message: err.Error()}
	}
	if err != nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonLocalFailure, Message: err.Error()}
	}
	sourceAddress := source.PublicAddress
	bindAddress := source.BindAddress
	key := poolKey(sourceAddress, secret.Host, secret.Port, "relay:"+relayRef+":"+secret.Username)
	domain := RecipientDomain(task)
	host := strings.TrimSuffix(secret.Host, ".")
	reservation, wait := t.limits.Reserve(sourceAddress, domain, host, time.Now().UTC())
	if wait > 0 {
		result := DeliveryResult{Status: DeliveryStatusDeferred, RemoteHost: host, RetryAfter: wait, Reason: ReasonDestinationThrottled, Message: "destination throttle capacity unavailable"}
		result.Attempts = []DeliveryAttempt{attemptFromResult(result)}
		return result
	}
	defer reservation.Release()
	result := t.send(ctx, task, msg, dialTarget{
		key: key, host: secret.Host, port: secret.Port, sourceIP: bindAddress,
		auth: &ravenclient.ClientAuth{Username: secret.Username, Password: secret.Password},
	})
	result.RemoteHost = host
	if cooldown := t.limits.ApplyResult(sourceAddress, domain, host, result, time.Now().UTC()); cooldown > 0 {
		result.RetryAfter = delivery.MaxDuration(result.RetryAfter, cooldown)
	}
	result.Attempts = []DeliveryAttempt{attemptFromResult(result)}
	return result
}

// mtaSTSPolicy returns the policy's MX hosts when a valid policy is in enforce mode.
//
// A lookup error means the policy client found no live policy and had no unexpired cached one, so
// a policy it already knew is never dropped here. RFC 8461 section 5.1 then requires delivering as
// though the domain published none; deferring would let anyone who can break the policy fetch
// delay mail without making it any safer. The downgrade is logged so it is not silent.
func (t *RavenTransport) mtaSTSPolicy(ctx context.Context, domain string, mxs []*net.MX) ([]*net.MX, bool) {
	if t.tlsPolicy == nil {
		return nil, false
	}
	policy, found, err := t.tlsPolicy.MTASTS(ctx, domain)
	if err != nil {
		telemetry.LoggerWithTrace(t.logger, ctx).WarnContext(ctx,
			"MTA-STS policy lookup failed and no cached policy applies; delivering without MTA-STS enforcement",
			"recipient_domain", domain, "err", err)
		return nil, false
	}
	if !found || policy.Mode != tlspolicy.ModeEnforce {
		return nil, false
	}
	allowed := make([]*net.MX, 0, len(mxs))
	for _, mx := range mxs {
		if policy.Allows(mx.Host) {
			allowed = append(allowed, mx)
		}
	}
	return allowed, true
}

// daneRecords reads the host's TLSA policy. A resolver that did not authenticate the answer is an
// error, not a missing policy: silently ignoring it would make DANE strippable.
func (t *RavenTransport) daneRecords(ctx context.Context, host string, port int) ([]tlspolicy.Record, bool, error) {
	if t.tlsPolicy == nil {
		return nil, false, nil
	}
	records, found, err := t.tlsPolicy.DANE(ctx, host, port)
	if err != nil {
		return nil, found, fmt.Errorf("DANE for %s: %w", host, err)
	}
	return records, found, nil
}

// tlsPoolKey keeps a connection pool per TLS policy, so an opportunistic connection is never
// reused for an MTA-STS-enforced or DANE-verified destination.
func tlsPoolKey(requireTLS bool, dane []tlspolicy.Record) string {
	if len(dane) > 0 {
		parts := make([]string, 0, len(dane))
		for _, record := range dane {
			parts = append(parts, fmt.Sprintf("%d/%d/%d/%x", record.Usage, record.Selector, record.Matching, record.Certificate))
		}
		sort.Strings(parts)
		return "|dane:" + strings.Join(parts, ",")
	}
	if requireTLS {
		return "|mta-sts"
	}
	return "|opportunistic"
}

// dialTarget is where one send connects: its connection pool's key, the host and port, the local
// address to bind, the relay credentials if any, and the resolved addresses to dial instead of
// the host when set.
type dialTarget struct {
	key        string
	host       string
	port       int
	sourceIP   string
	auth       *ravenclient.ClientAuth
	addresses  []netip.Addr
	requireTLS bool
	dane       []tlspolicy.Record
}

func (t *RavenTransport) send(ctx context.Context, task *events.SmtpEgressTask, msg Message, target dialTarget) DeliveryResult {
	if msg.Body == nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonUnreadableMessage, Message: "no stored message to send"}
	}
	envelope := msg.Envelope
	data, err := SignedReader(msg.Headers, msg.Body)
	if err != nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonUnreadableMessage, Message: err.Error()}
	}
	pool := t.getPool(target)
	opts := ravenclient.SendOptions{
		PreferBDAT: envelope.BodyType == ravenmail.BodyTypeBinaryMIME,
		ChunkSize:  t.cfg.BDATChunkBytes,
	}
	var result *ravenclient.SendResult
	var tlsActive bool
	if deliveryByOptional(task) {
		result, tlsActive, err = pool.SendRawOptionalDeliveryBy(ctx, envelope, data, opts)
	} else {
		result, tlsActive, err = pool.SendRaw(ctx, envelope, data, opts)
	}
	if err != nil {
		delivery := classifySendError(err, result)
		delivery.TLS = tlsActive
		return delivery
	}
	if result != nil && result.Response != nil {
		return DeliveryResult{
			Status:       DeliveryStatusDelivered,
			SMTPCode:     result.Response.Code,
			EnhancedCode: result.Response.EnhancedCode,
			Message:      result.Response.Message,
			Reason:       ReasonDelivered,
			TLS:          tlsActive,
		}
	}
	return DeliveryResult{Status: DeliveryStatusDelivered, Reason: ReasonDelivered, TLS: tlsActive}
}

func (t *RavenTransport) getPool(target dialTarget) *ConnectionPool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if pool := t.pools[target.key]; pool != nil {
		return pool
	}
	tlsConfig := t.tlsConfig
	if tlsConfig == nil {
		tlsConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	}
	tlsConfig = tlsConfig.Clone()
	tlsConfig.ServerName = target.host
	if len(target.dane) > 0 {
		records := target.dane
		tlsConfig.InsecureSkipVerify = tlspolicy.NeedsInsecureSkipVerify(records) // #nosec G402 -- DANE-EE replaces the PKIX chain with the TLSA match
		tlsConfig.VerifyConnection = func(state tls.ConnectionState) error {
			return tlspolicy.Verify(records, state)
		}
	}
	dialHosts := []string{target.host}
	if len(target.addresses) > 0 {
		dialHosts = make([]string, 0, len(target.addresses))
		for _, address := range target.addresses {
			dialHosts = append(dialHosts, address.String())
		}
	}
	newDialer := t.newDialer
	if newDialer == nil {
		newDialer = ravenclient.NewDialer
	}
	dialers := make([]*ravenclient.Dialer, 0, len(dialHosts))
	for _, dialHost := range dialHosts {
		dialer := newDialer(dialHost, target.port)
		dialer.LocalName = t.cfg.EHLOHostname
		dialer.LocalAddr = target.sourceIP
		dialer.Auth = target.auth
		dialer.StartTLS = t.cfg.StartTLSOpportunistic || target.requireTLS
		// Opportunistic TLS (RFC 7435) falls back to plaintext on a failed handshake. MTA-STS in
		// enforce mode and any DANE record turn that fallback off for this destination, and DANE
		// replaces PKIX verification with the TLSA match.
		dialer.RequireTLS = target.requireTLS
		dialer.ConnectTimeout = time.Duration(t.cfg.ConnectTimeoutSeconds) * time.Second
		dialer.ReadTimeout = time.Duration(t.cfg.ReadTimeoutSeconds) * time.Second
		dialer.WriteTimeout = time.Duration(t.cfg.WriteTimeoutSeconds) * time.Second
		dialer.TLSConfig = tlsConfig
		dialers = append(dialers, dialer)
	}
	pool := NewConnectionPool(
		ravenSMTPDialer{dialers: dialers},
		t.cfg.ConnectionPoolSize,
		t.cfg.MaxMessagesPerConnection,
		time.Duration(t.cfg.MaxConnectionIdleSeconds)*time.Second,
	)
	t.pools[target.key] = pool
	return pool
}

// Close drains all pooled SMTP connections, returning the first close
// error if any.
func (t *RavenTransport) Close() error {
	t.mu.Lock()
	defer t.mu.Unlock()
	var err error
	for key, pool := range t.pools {
		if closeErr := pool.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close smtp egress pool %q: %w", key, closeErr)
		}
	}
	return err
}

type ravenSMTPDialer struct {
	dialers []*ravenclient.Dialer
}

// Dial tries each configured dialer in order and returns the first successful SMTP client.
func (d ravenSMTPDialer) Dial(ctx context.Context) (smtpClient, error) {
	var lastErr error
	for _, dialer := range d.dialers {
		client, err := dialer.DialContext(ctx)
		if err == nil {
			return client, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	if lastErr == nil {
		return nil, fmt.Errorf("no SMTP destination addresses")
	}
	return nil, lastErr
}

func (t *RavenTransport) resolveMXAddresses(ctx context.Context, host, bindAddress string, allowPrivate bool) ([]netip.Addr, error) {
	addresses, err := t.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve MX host %q: %w", host, err)
	}
	public := make([]netip.Addr, 0, len(addresses))
	seen := make(map[netip.Addr]struct{}, len(addresses))
	for _, address := range addresses {
		address = address.Unmap()
		if err := httpguard.ValidatePublicDestinationAddr(address, nil, allowPrivate, "SMTP MX"); err != nil {
			continue
		}
		if _, ok := seen[address]; ok {
			continue
		}
		seen[address] = struct{}{}
		public = append(public, address)
	}
	if len(public) == 0 {
		return nil, fmt.Errorf("MX host %q: %w", host, errMXNoPublicAddresses)
	}
	dialable := addressesForSourceFamily(public, bindAddress)
	if len(dialable) == 0 {
		return nil, fmt.Errorf("MX host %q: %w", host, errMXNoCompatibleAddresses)
	}
	return dialable, nil
}

// addressesForSourceFamily drops resolved addresses whose IP family cannot be
// bound to the sender address. A pool identity is one family, and net.Dialer
// rejects a destination in another family before it sends a packet, so keeping
// such an address would report the mismatch as a network connect failure rather
// than as a resolution failure. An empty or unparseable sender address leaves
// the list unchanged: the family is then unknown, and the dialer stays
// responsible for rejecting an address it cannot bind.
func addressesForSourceFamily(addresses []netip.Addr, bindAddress string) []netip.Addr {
	bind, err := netip.ParseAddr(strings.TrimSpace(bindAddress))
	if err != nil {
		return addresses
	}
	bind = bind.Unmap()
	dialable := make([]netip.Addr, 0, len(addresses))
	for _, address := range addresses {
		if address.Is4() == bind.Is4() {
			dialable = append(dialable, address)
		}
	}
	return dialable
}

// errMXNoPublicAddresses marks an MX host that resolved only to addresses that
// are not valid public SMTP destinations.
var errMXNoPublicAddresses = errors.New("resolved no public addresses")

// errMXNoCompatibleAddresses marks an MX host that resolved only to addresses in
// a family the configured sender address cannot bind, so no attempt could reach
// it regardless of network conditions.
var errMXNoCompatibleAddresses = errors.New("resolved no addresses compatible with the sender address")

// deliveryByOptional reports whether the task targets a final delivery host.
// A direct-MX destination must not be required to implement RFC 2852: the task
// deadline already enforces the accepted window, and the BY parameter is sent
// only when the destination advertises it. A smarthost relay must support
// DELIVERBY when the envelope requests it, so a relay cannot silently accept a
// deadline-aware message it will not honor.
func deliveryByOptional(task *events.SmtpEgressTask) bool {
	_, direct := task.GetDeliveryTarget().GetTarget().(*events.SmtpDeliveryTarget_DirectMx)
	return direct
}

func classifySendError(err error, result *ravenclient.SendResult) DeliveryResult {
	if errors.Is(err, ravenclient.ErrRequireTLSNotSupported) {
		// raven joins this sentinel with the 550 5.7.30 reply, so keep the remote
		// code and enhanced status for the bounce DSN and the attempt history
		// rather than reporting a bare local failure.
		delivery := DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonRequireTLSUnsupported, Message: err.Error()}
		if smtpErr, ok := errors.AsType[*ravenclient.SMTPError](err); ok {
			delivery.SMTPCode = smtpErr.Code
			delivery.EnhancedCode = smtpErr.EnhancedCode
			delivery.Message = smtpErr.Message
		}
		return delivery
	}
	if reason, ok := unsupportedExtensionReason(err); ok {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: reason, Message: err.Error()}
	}
	if smtpErr, ok := errors.AsType[*ravenclient.SMTPError](err); ok {
		status := DeliveryStatusFailed
		reason := ReasonSMTPPermanent
		if smtpErr.IsTransient() {
			status = DeliveryStatusDeferred
			reason = ReasonSMTPTransient
		}
		return DeliveryResult{Status: status, SMTPCode: smtpErr.Code, EnhancedCode: smtpErr.EnhancedCode, Reason: reason, Message: smtpErr.Message}
	}
	if delivery, ok := recipientError(result); ok {
		return delivery
	}
	return DeliveryResult{Status: DeliveryStatusDeferred, Reason: classifyNetworkError(err), Message: err.Error()}
}

// unsupportedExtensionReason maps a send refused for an SMTP extension the server lacks.
func unsupportedExtensionReason(err error) (DeliveryReason, bool) {
	switch {
	case errors.Is(err, ravenclient.ErrDeliveryByNotSupported):
		return ReasonDeliveryByUnsupported, true
	case errors.Is(err, errMissingSMTPUTF8):
		return ReasonExtensionSMTPUTF8, true
	case errors.Is(err, errMissing8BitMIME):
		return ReasonExtension8BitMIME, true
	case errors.Is(err, errMissingBinaryMIME):
		return ReasonExtensionBinaryMIME, true
	case errors.Is(err, errMissingChunking):
		return ReasonExtensionChunking, true
	case errors.Is(err, ravenclient.ErrExtensionNotSupported):
		return ReasonExtensionUnsupported, true
	}
	return "", false
}

// recipientError returns the first recipient reply that refused the message.
func recipientError(result *ravenclient.SendResult) (DeliveryResult, bool) {
	if result == nil {
		return DeliveryResult{}, false
	}
	for _, rcpt := range result.RecipientResults {
		if rcpt.Response == nil {
			continue
		}
		if rcpt.Response.IsTransientError() {
			return DeliveryResult{Status: DeliveryStatusDeferred, SMTPCode: rcpt.Response.Code, EnhancedCode: rcpt.Response.EnhancedCode, Reason: ReasonRecipientTransient, Message: rcpt.Response.Message}, true
		}
		if rcpt.Response.IsPermanentError() {
			return DeliveryResult{Status: DeliveryStatusFailed, SMTPCode: rcpt.Response.Code, EnhancedCode: rcpt.Response.EnhancedCode, Reason: ReasonRecipientPermanent, Message: rcpt.Response.Message}, true
		}
	}
	return DeliveryResult{}, false
}

// classifyNetworkError maps a connection-level send failure to a bounded reason
// so operators can distinguish DNS, connect, TLS, and timeout failures without
// relying on error text.
func classifyNetworkError(err error) DeliveryReason {
	if err == nil {
		return ReasonDeliveryFailed
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return ReasonTimeout
	}
	if errors.Is(err, context.Canceled) {
		return ReasonDeliveryFailed
	}
	if dnsErr, ok := errors.AsType[*net.DNSError](err); ok {
		if dnsErr.IsTemporary {
			return ReasonDNSTemporary
		}
		return ReasonDNSFailure
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ReasonTimeout
	}
	if _, ok := errors.AsType[*tls.CertificateVerificationError](err); ok {
		return ReasonTLSFailure
	}
	if _, ok := errors.AsType[tls.RecordHeaderError](err); ok {
		return ReasonTLSFailure
	}
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return ReasonConnectFailure
	}
	return ReasonNetworkFailure
}

func (t *RavenTransport) sortMX(mxs []*net.MX) {
	t.rngMu.Lock()
	defer t.rngMu.Unlock()
	sortMX(mxs, t.rng)
}

func poolKey(sourceIP, host string, port int, mode string) string {
	return sourceIP + "|" + strings.ToLower(host) + "|" + fmt.Sprint(port) + "|" + mode
}

func directMXPoolKey(sourceIP, host string, port int, addresses []netip.Addr) string {
	canonical := make([]string, 0, len(addresses))
	for _, address := range addresses {
		canonical = append(canonical, address.Unmap().String())
	}
	sort.Strings(canonical)
	return poolKey(sourceIP, host, port, "starttls:"+strings.Join(canonical, ","))
}

func isTemporaryDNSError(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsTemporary
}

func sortMX(mxs []*net.MX, rng *rand.Rand) {
	sort.SliceStable(mxs, func(i, j int) bool { return mxs[i].Pref < mxs[j].Pref })
	if rng == nil {
		return
	}
	for start := 0; start < len(mxs); {
		end := start + 1
		for end < len(mxs) && mxs[end].Pref == mxs[start].Pref {
			end++
		}
		rng.Shuffle(end-start, func(i, j int) {
			mxs[start+i], mxs[start+j] = mxs[start+j], mxs[start+i]
		})
		start = end
	}
}

// SignedReader prepends prepared headers to the spool file for streaming
// send, rewinding the file first.
func SignedReader(headers string, file *os.File) (io.Reader, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("seek spool file before streaming send: %w", err)
	}
	return ravenmail.NewHeaderPrependedReader(headers, file), nil
}
