package smtp

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"net/netip"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	ravenclient "github.com/synqronlabs/raven/client"
	ravenmail "github.com/synqronlabs/raven/mail"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/delivery"
	"corbie.sh/httpguard"
	controlplane "corbie.sh/secrets"
	db "corbie.sh/store/postgres/gen"
)

// DeliveryResult reports one delivery attempt: terminal status, SMTP
// evidence, remote host, and retry hint when deferred.
type DeliveryResult struct {
	Status       DeliveryStatus
	SMTPCode     int
	EnhancedCode string
	Message      string
	RemoteHost   string
	RetryAfter   time.Duration
	Reason       DeliveryReason
	Attempts     []DeliveryAttempt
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
}

func attemptFromResult(result DeliveryResult) DeliveryAttempt {
	return DeliveryAttempt{
		Host:         result.RemoteHost,
		Status:       result.Status,
		Reason:       result.Reason,
		SMTPCode:     result.SMTPCode,
		EnhancedCode: result.EnhancedCode,
		Message:      result.Message,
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
	Deliver(ctx context.Context, task *events.SmtpEgressTask, envelope ravenmail.Envelope, signedHeaders string, source DeliverySource) DeliveryResult
}

// DeliverySource identifies the bound source address for one delivery,
// used for reputation warmup and per-destination throttling.
type DeliverySource struct {
	PublicAddress string
	BindAddress   string
}

type relaySecretStore interface {
	GetSMTPRelay(ctx context.Context, tenantID uuid.UUID, relayRef string) (controlplane.SMTPRelaySecret, error)
}

// RavenTransport delivers via direct MX or smarthost relay with pooled
// connections, per-destination limits, and TLS. Use NewRavenTransport to
// construct; Close drains pooled connections.
type RavenTransport struct {
	cfg       config.SMTPEgress
	resolver  MXResolver
	queries   relayQuerier
	secrets   relaySecretStore
	limits    *DestinationLimiter
	tlsConfig *tls.Config
	mu        sync.Mutex
	rngMu     sync.Mutex
	pools     map[string]*ConnectionPool
	rng       *rand.Rand
	newDialer func(string, int) *ravenclient.Dialer
}

type relayQuerier interface {
	GetSMTPRelayByRef(ctx context.Context, arg db.GetSMTPRelayByRefParams) (db.SmtpRelay, error)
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
func NewRavenTransport(cfg config.SMTPEgress, queries relayQuerier, secrets relaySecretStore) *RavenTransport {
	return &RavenTransport{
		cfg:       cfg,
		resolver:  netMXResolver{},
		queries:   queries,
		secrets:   secrets,
		limits:    NewDestinationLimiter(cfg.DestinationDefault),
		pools:     make(map[string]*ConnectionPool),
		rng:       rand.New(rand.NewSource(time.Now().UnixNano())), // #nosec G404 -- MX shuffle only, not security-sensitive
		newDialer: ravenclient.NewDialer,
	}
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
func (t *RavenTransport) Deliver(ctx context.Context, task *events.SmtpEgressTask, envelope ravenmail.Envelope, signedHeaders string, source DeliverySource) DeliveryResult {
	switch target := task.GetDeliveryTarget().GetTarget().(type) {
	case *events.SmtpDeliveryTarget_DirectMx:
		return t.deliverDirect(ctx, task, envelope, signedHeaders, source)
	case *events.SmtpDeliveryTarget_SmarthostRelay:
		return t.deliverSmarthost(ctx, task, target.SmarthostRelay.GetRelayRef(), envelope, signedHeaders, source)
	default:
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonUnsupportedTarget, Message: "unsupported smtp delivery target"}
	}
}

func (t *RavenTransport) deliverDirect(ctx context.Context, task *events.SmtpEgressTask, envelope ravenmail.Envelope, signedHeaders string, source DeliverySource) DeliveryResult {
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
	attempts := make([]DeliveryAttempt, 0, len(mxs))
	var last DeliveryResult
	for _, mx := range mxs {
		host := strings.TrimSuffix(mx.Host, ".")
		addresses, err := t.resolveMXAddresses(ctx, host, source.BindAddress)
		if err != nil {
			status := DeliveryStatusFailed
			reason := ReasonMXAddressFailure
			switch {
			case errors.Is(err, errMXNoPublicAddresses):
				reason = ReasonMXNoPublicAddress
			case errors.Is(err, errMXNoCompatibleAddresses):
				reason = ReasonMXAddressFamilyUnsupported
			case isTemporaryDNSError(err):
				status = DeliveryStatusDeferred
				reason = ReasonDNSTemporary
			}
			last = DeliveryResult{Status: status, RemoteHost: host, Reason: reason, Message: err.Error()}
			attempts = append(attempts, attemptFromResult(last))
			continue
		}
		reservation, wait := t.limits.Reserve(source.PublicAddress, domain, host, time.Now().UTC())
		if wait > 0 {
			last = DeliveryResult{Status: DeliveryStatusDeferred, RemoteHost: host, RetryAfter: wait, Reason: ReasonDestinationThrottled, Message: "destination throttle capacity unavailable"}
			attempts = append(attempts, attemptFromResult(last))
			continue
		}
		result := t.send(ctx, task, envelope, signedHeaders, dialTarget{
			key: directMXPoolKey(source.PublicAddress, host, t.cfg.DirectMXPort, addresses), host: host,
			port: t.cfg.DirectMXPort, sourceIP: source.BindAddress, addresses: addresses,
		})
		reservation.Release()
		result.RemoteHost = host
		if cooldown := t.limits.ApplyResult(source.PublicAddress, domain, host, result, time.Now().UTC()); cooldown > 0 {
			result.RetryAfter = delivery.MaxDuration(result.RetryAfter, cooldown)
		}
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

func (t *RavenTransport) deliverSmarthost(ctx context.Context, task *events.SmtpEgressTask, relayRef string, envelope ravenmail.Envelope, signedHeaders string, source DeliverySource) DeliveryResult {
	if t.queries == nil || t.secrets == nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonLocalFailure, Message: "smarthost resolver is not configured"}
	}
	tenantID, err := uuid.Parse(task.GetMetadata().GetTenantId())
	if err != nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonLocalFailure, Message: err.Error()}
	}
	relay, err := t.queries.GetSMTPRelayByRef(ctx, db.GetSMTPRelayByRefParams{TenantID: tenantID, RelayRef: relayRef})
	if err != nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonLocalFailure, Message: err.Error()}
	}
	if relay.IsActive != nil && !*relay.IsActive {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonLocalFailure, Message: "smarthost relay is inactive"}
	}
	secret, err := t.secrets.GetSMTPRelay(ctx, tenantID, relay.VaultPath)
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
	result := t.send(ctx, task, envelope, signedHeaders, dialTarget{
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

// dialTarget is where one send connects: its connection pool's key, the host and port, the local
// address to bind, the relay credentials if any, and the resolved addresses to dial instead of
// the host when set.
type dialTarget struct {
	key       string
	host      string
	port      int
	sourceIP  string
	auth      *ravenclient.ClientAuth
	addresses []netip.Addr
}

func (t *RavenTransport) send(ctx context.Context, task *events.SmtpEgressTask, envelope ravenmail.Envelope, signedHeaders string, target dialTarget) DeliveryResult {
	file, err := os.Open(task.GetPayload().GetSpoolKey())
	if err != nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonUnreadableMessage, Message: err.Error()}
	}
	defer func() {
		_ = file.Close()
	}()
	data, err := SignedReader(signedHeaders, file)
	if err != nil {
		return DeliveryResult{Status: DeliveryStatusFailed, Reason: ReasonUnreadableMessage, Message: err.Error()}
	}
	pool := t.getPool(target)
	opts := ravenclient.SendOptions{
		PreferBDAT: envelope.BodyType == ravenmail.BodyTypeBinaryMIME,
		ChunkSize:  t.cfg.BDATChunkBytes,
	}
	var result *ravenclient.SendResult
	if deliveryByOptional(task) {
		result, err = pool.SendRawOptionalDeliveryBy(ctx, envelope, data, opts)
	} else {
		result, err = pool.SendRaw(ctx, envelope, data, opts)
	}
	if err != nil {
		return classifySendError(err, result)
	}
	if result != nil && result.Response != nil {
		return DeliveryResult{
			Status:       DeliveryStatusDelivered,
			SMTPCode:     result.Response.Code,
			EnhancedCode: result.Response.EnhancedCode,
			Message:      result.Response.Message,
			Reason:       ReasonDelivered,
		}
	}
	return DeliveryResult{Status: DeliveryStatusDelivered, Reason: ReasonDelivered}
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
		dialer.StartTLS = t.cfg.StartTLSOpportunistic
		// Opportunistic TLS (RFC 7435): raven falls back to plaintext when the
		// handshake fails. Envelope REQUIRETLS is enforced per message at send
		// time, which a shared per-destination pool cannot express per dial.
		dialer.RequireTLS = false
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

func (t *RavenTransport) resolveMXAddresses(ctx context.Context, host, bindAddress string) ([]netip.Addr, error) {
	addresses, err := t.resolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, fmt.Errorf("resolve MX host %q: %w", host, err)
	}
	public := make([]netip.Addr, 0, len(addresses))
	seen := make(map[netip.Addr]struct{}, len(addresses))
	for _, address := range addresses {
		address = address.Unmap()
		if err := httpguard.ValidatePublicDestinationAddr(address, nil, false, "SMTP MX"); err != nil {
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
