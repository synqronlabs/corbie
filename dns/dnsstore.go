// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package dns projects Corbie DNS records into the CoreDNS etcd plugin's
// SkyDNS-compatible key/value shape.
package dns

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"sort"
	"strings"

	"corbie.sh/dns/etcd"
)

// SkyDNS projection defaults and bounce MX priority for managed DNS records
// published through etcd. TTL and zone changes affect record freshness and
// must stay compatible with resolvers.
const (
	DefaultPathPrefix = "/skydns"
	DefaultTTL        = uint32(300)
	DefaultZone       = "corbie.mx"
	BounceMXPriority  = uint16(10)
	spfReconcileBatch = 100
)

// Config controls DNS record projection into etcd.
type Config struct {
	PathPrefix string
	Zone       string
	DefaultTTL uint32
}

// Store publishes DNS records into etcd.
type Store struct {
	kv  etcd.Store
	cfg Config
}

// SendingDomainRecords contains the token-specific platform DNS records for one
// onboarded customer sending domain. Bounce SPF and MX records are served by a
// static wildcard and are intentionally not projected through the SkyDNS data
// model, which cannot safely represent TXT and hostname-backed MX records at
// the same owner.
type SendingDomainRecords struct {
	Token       string
	DKIMActive  string
	DKIMStaging string
	TTL         uint32
}

type serviceRecord struct {
	Host        string `json:"host,omitempty"`
	Port        int    `json:"port,omitempty"`
	Priority    int    `json:"priority,omitempty"`
	Weight      int    `json:"weight,omitempty"`
	Text        string `json:"text,omitempty"`
	Mail        bool   `json:"mail,omitempty"`
	TTL         uint32 `json:"ttl,omitempty"`
	TargetStrip int    `json:"targetstrip,omitempty"`
	Group       string `json:"group,omitempty"`
}

// New returns a DNS store backed by kv.
func New(kv etcd.Store, cfg Config) (*Store, error) {
	if kv == nil {
		return nil, fmt.Errorf("dnsstore: etcd store must not be nil")
	}
	cfg = normalizeConfig(cfg)
	if cfg.Zone == "" {
		return nil, fmt.Errorf("dnsstore: zone must not be empty")
	}
	return &Store{kv: kv, cfg: cfg}, nil
}

// Config returns the resolved store config.
func (s *Store) Config() Config {
	return s.cfg
}

// PublishTXT publishes one TXT RRset member.
func (s *Store) PublishTXT(ctx context.Context, name, id, text string, ttl uint32) error {
	ops, err := TXT(name, id, text, ttl, s.cfg)
	if err != nil {
		return err
	}
	return s.kv.Apply(ctx, ops)
}

// PublishCNAME publishes one CNAME record.
func (s *Store) PublishCNAME(ctx context.Context, name, target string, ttl uint32) error {
	ops, err := CNAME(name, target, ttl, s.cfg)
	if err != nil {
		return err
	}
	return s.kv.Apply(ctx, ops)
}

// PublishPTR publishes one reverse-DNS PTR record.
func (s *Store) PublishPTR(ctx context.Context, ip, target string, ttl uint32) error {
	ops, err := PTR(ip, target, ttl, s.cfg)
	if err != nil {
		return err
	}
	return s.kv.Apply(ctx, ops)
}

// ReconcileAuthorizedSendingSources projects the configured SPF membership
// set. New records are published before stale records are removed so a config
// rollout does not create an authorization gap.
func (s *Store) ReconcileAuthorizedSendingSources(ctx context.Context, sources []string) error {
	desired, err := authorizedSendingSourceRecords(sources, s.cfg)
	if err != nil {
		return err
	}
	prefix, err := KeyForName("_spf."+s.cfg.Zone, s.cfg)
	if err != nil {
		return err
	}
	existingEntries, err := s.kv.ListPrefix(ctx, prefix+"/")
	if err != nil {
		return err
	}
	existing := make(map[string]string, len(existingEntries))
	for _, entry := range existingEntries {
		existing[entry.Key] = entry.Value
	}

	putKeys := make([]string, 0, len(desired))
	for key, value := range desired {
		if existing[key] != value {
			putKeys = append(putKeys, key)
		}
	}
	sort.Strings(putKeys)
	for start := 0; start < len(putKeys); start += spfReconcileBatch {
		end := min(start+spfReconcileBatch, len(putKeys))
		ops := make([]etcd.Op, 0, end-start)
		for _, key := range putKeys[start:end] {
			ops = append(ops, etcd.Op{Type: etcd.OpPut, Key: key, Value: desired[key]})
		}
		if err := s.kv.Apply(ctx, ops); err != nil {
			return fmt.Errorf("dnsstore: publish SPF membership: %w", err)
		}
	}

	deleteKeys := make([]string, 0)
	for key := range existing {
		if _, ok := desired[key]; !ok {
			deleteKeys = append(deleteKeys, key)
		}
	}
	sort.Strings(deleteKeys)
	for start := 0; start < len(deleteKeys); start += spfReconcileBatch {
		end := min(start+spfReconcileBatch, len(deleteKeys))
		ops := make([]etcd.Op, 0, end-start)
		for _, key := range deleteKeys[start:end] {
			ops = append(ops, etcd.Op{Type: etcd.OpDelete, Key: key})
		}
		if err := s.kv.Apply(ctx, ops); err != nil {
			return fmt.Errorf("dnsstore: remove stale SPF membership: %w", err)
		}
	}
	return nil
}

// PublishSendingDomain publishes the token-specific DKIM records for one
// sending domain.
func (s *Store) PublishSendingDomain(ctx context.Context, records SendingDomainRecords) error {
	ops, err := SendingDomain(records, s.cfg)
	if err != nil {
		return err
	}
	return s.kv.Apply(ctx, ops)
}

// DeleteName deletes all record entries below one owner name.
func (s *Store) DeleteName(ctx context.Context, name string) error {
	key, err := KeyForName(name, s.cfg)
	if err != nil {
		return err
	}
	return s.kv.DeletePrefix(ctx, key+"/")
}

// DeleteSendingDomain deletes all platform-side records for one token.
func (s *Store) DeleteSendingDomain(ctx context.Context, token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return fmt.Errorf("dnsstore: token must not be empty")
	}
	ops := []etcd.Op{
		deletePrefixOp(ownerKey(token+".bounces."+s.cfg.Zone, s.cfg)),
		deletePrefixOp(ownerKey(token+".s1._domainkey.dkim."+s.cfg.Zone, s.cfg)),
		deletePrefixOp(ownerKey(token+".s2._domainkey.dkim."+s.cfg.Zone, s.cfg)),
	}
	return s.kv.Apply(ctx, ops)
}

// SendingDomain returns the atomic DKIM operations needed for one onboarded
// domain. Bounce SPF and MX records are served from the authoritative static
// wildcard zone.
func SendingDomain(records SendingDomainRecords, cfg Config) ([]etcd.Op, error) {
	cfg = normalizeConfig(cfg)
	records.Token = strings.TrimSpace(records.Token)
	records.DKIMActive = strings.TrimSpace(records.DKIMActive)
	records.DKIMStaging = strings.TrimSpace(records.DKIMStaging)
	if records.Token == "" {
		return nil, fmt.Errorf("dnsstore: token must not be empty")
	}
	if records.DKIMActive == "" {
		return nil, fmt.Errorf("dnsstore: active DKIM record must not be empty")
	}
	if records.DKIMStaging == "" {
		return nil, fmt.Errorf("dnsstore: staging DKIM record must not be empty")
	}
	ttl := records.TTL
	if ttl == 0 {
		ttl = cfg.DefaultTTL
	}

	ops := make([]etcd.Op, 0, 2)
	activeOps, err := TXT(records.Token+".s1._domainkey.dkim."+cfg.Zone, "dkim", records.DKIMActive, ttl, cfg)
	if err != nil {
		return nil, err
	}
	ops = append(ops, activeOps...)

	stagingOps, err := TXT(records.Token+".s2._domainkey.dkim."+cfg.Zone, "dkim", records.DKIMStaging, ttl, cfg)
	if err != nil {
		return nil, err
	}
	ops = append(ops, stagingOps...)
	return ops, nil
}

// TXT returns operations for one TXT record member.
func TXT(name, id, text string, ttl uint32, cfg Config) ([]etcd.Op, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("dnsstore: TXT text must not be empty")
	}
	return recordOps(name, id, serviceRecord{Text: text, TTL: resolveTTL(ttl, cfg)}, cfg)
}

// A returns operations for one A record.
func A(name, id, address string, ttl uint32, cfg Config) ([]etcd.Op, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(address))
	if err != nil || !addr.Is4() {
		return nil, fmt.Errorf("dnsstore: A record address %q must be IPv4", address)
	}
	return recordOps(name, id, serviceRecord{Host: addr.String(), TTL: resolveTTL(ttl, cfg)}, cfg)
}

// MX returns operations for one mail exchanger record.
func MX(name, target string, priority uint16, ttl uint32, cfg Config) ([]etcd.Op, error) {
	target = normalizeFQDN(target)
	if target == "" {
		return nil, fmt.Errorf("dnsstore: MX target must not be empty")
	}
	return recordOps(name, "mx", serviceRecord{
		Host:     target,
		Priority: int(priority),
		Mail:     true,
		TTL:      resolveTTL(ttl, cfg),
	}, cfg)
}

// CNAME returns operations for one CNAME record.
func CNAME(name, target string, ttl uint32, cfg Config) ([]etcd.Op, error) {
	target = normalizeFQDN(target)
	if target == "" {
		return nil, fmt.Errorf("dnsstore: CNAME target must not be empty")
	}
	return recordOps(name, "cname", serviceRecord{Host: target, TTL: resolveTTL(ttl, cfg)}, cfg)
}

// PTR returns operations for one PTR record.
func PTR(ip, target string, ttl uint32, cfg Config) ([]etcd.Op, error) {
	reverseName, err := PTRName(ip)
	if err != nil {
		return nil, err
	}
	target = normalizeFQDN(target)
	if target == "" {
		return nil, fmt.Errorf("dnsstore: PTR target must not be empty")
	}
	return recordOps(reverseName, "ptr", serviceRecord{Host: target, TTL: resolveTTL(ttl, cfg)}, cfg)
}

// PTRName converts an IP address to its reverse DNS owner name.
func PTRName(ip string) (string, error) {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return "", fmt.Errorf("dnsstore: parse PTR IP %q: %w", ip, err)
	}
	if addr.Is4() {
		octets := addr.As4()
		return fmt.Sprintf("%d.%d.%d.%d.in-addr.arpa", octets[3], octets[2], octets[1], octets[0]), nil
	}

	addr = addr.Unmap()
	hex := fmt.Sprintf("%032x", addr.As16())
	labels := make([]string, 0, len(hex))
	for i := len(hex) - 1; i >= 0; i-- {
		labels = append(labels, string(hex[i]))
	}
	return strings.Join(labels, ".") + ".ip6.arpa", nil
}

func authorizedSendingSourceRecords(sources []string, cfg Config) (map[string]string, error) {
	cfg = normalizeConfig(cfg)
	desired := make(map[string]string)
	for _, source := range sources {
		source = strings.TrimSpace(source)
		if source == "" {
			return nil, fmt.Errorf("dnsstore: authorized sending source must not be empty")
		}
		add := addAddressRecord
		if strings.Contains(source, "/") {
			add = addPrefixRecords
		}
		if err := add(desired, source, cfg); err != nil {
			return nil, err
		}
	}
	return desired, nil
}

// addPrefixRecords adds the net24 membership record for each /24 of a canonical IPv4 /22 or /24.
func addPrefixRecords(desired map[string]string, source string, cfg Config) error {
	prefix, err := netip.ParsePrefix(source)
	if err != nil {
		return fmt.Errorf("dnsstore: parse authorized source %q: %w", source, err)
	}
	if !prefix.Addr().Is4() || (prefix.Bits() != 22 && prefix.Bits() != 24) || prefix != prefix.Masked() {
		return fmt.Errorf("dnsstore: authorized source %q must be a canonical IPv4 /22 or /24", source)
	}
	count := 1
	if prefix.Bits() == 22 {
		count = 4
	}
	base := prefix.Addr().As4()
	for offset := range count {
		third := int(base[2]) + offset
		owner := fmt.Sprintf("%d.%d.%d.net24._spf.%s", third, base[1], base[0], cfg.Zone)
		if err := addMembershipRecord(desired, owner, cfg); err != nil {
			return err
		}
	}
	return nil
}

// addAddressRecord adds the exact-address membership record for one IP address.
func addAddressRecord(desired map[string]string, source string, cfg Config) error {
	addr, err := netip.ParseAddr(source)
	if err != nil {
		return fmt.Errorf("dnsstore: parse authorized source %q: %w", source, err)
	}
	owner, err := exactSPFOwner(addr.Unmap(), cfg.Zone)
	if err != nil {
		return err
	}
	return addMembershipRecord(desired, owner, cfg)
}

func exactSPFOwner(addr netip.Addr, zone string) (string, error) {
	if !addr.IsValid() {
		return "", fmt.Errorf("dnsstore: invalid authorized sending address")
	}
	if addr.Is4() {
		octets := addr.As4()
		return fmt.Sprintf(
			"%d.%d.%d.%d.ip._spf.%s",
			octets[3],
			octets[2],
			octets[1],
			octets[0],
			zone,
		), nil
	}
	hex := fmt.Sprintf("%032x", addr.As16())
	labels := make([]string, 0, len(hex))
	for i := len(hex) - 1; i >= 0; i-- {
		labels = append(labels, string(hex[i]))
	}
	return strings.Join(labels, ".") + ".ip._spf." + zone, nil
}

func addMembershipRecord(desired map[string]string, owner string, cfg Config) error {
	ops, err := A(owner, "membership", "127.0.0.2", cfg.DefaultTTL, cfg)
	if err != nil {
		return err
	}
	desired[ops[0].Key] = ops[0].Value
	return nil
}

// KeyForName converts a DNS owner name into the CoreDNS etcd key prefix.
func KeyForName(name string, cfg Config) (string, error) {
	cfg = normalizeConfig(cfg)
	name = normalizeFQDN(name)
	if name == "" {
		return "", fmt.Errorf("dnsstore: name must not be empty")
	}

	labels := strings.Split(strings.TrimSuffix(name, "."), ".")
	for i, j := 0, len(labels)-1; i < j; i, j = i+1, j-1 {
		labels[i], labels[j] = labels[j], labels[i]
	}
	return cfg.PathPrefix + "/" + strings.Join(labels, "/"), nil
}

func recordOps(name, id string, record serviceRecord, cfg Config) ([]etcd.Op, error) {
	id = sanitizeID(id)
	if id == "" {
		return nil, fmt.Errorf("dnsstore: record id must not be empty")
	}
	key, err := KeyForName(name, cfg)
	if err != nil {
		return nil, err
	}
	value, err := json.Marshal(record)
	if err != nil {
		return nil, fmt.Errorf("dnsstore: encode %q: %w", name, err)
	}
	return []etcd.Op{{
		Type:  etcd.OpPut,
		Key:   key + "/" + id,
		Value: string(value),
	}}, nil
}

func ownerKey(name string, cfg Config) string {
	key, err := KeyForName(name, cfg)
	if err != nil {
		return ""
	}
	return key
}

func deletePrefixOp(ownerKey string) etcd.Op {
	return etcd.Op{Type: etcd.OpDeletePrefix, Key: ownerKey + "/"}
}

func normalizeConfig(cfg Config) Config {
	cfg.PathPrefix = strings.TrimSpace(cfg.PathPrefix)
	if cfg.PathPrefix == "" {
		cfg.PathPrefix = DefaultPathPrefix
	}
	if !strings.HasPrefix(cfg.PathPrefix, "/") {
		cfg.PathPrefix = "/" + cfg.PathPrefix
	}
	cfg.PathPrefix = strings.TrimRight(cfg.PathPrefix, "/")
	if cfg.PathPrefix == "" {
		cfg.PathPrefix = DefaultPathPrefix
	}

	cfg.Zone = normalizeFQDN(cfg.Zone)
	if cfg.Zone == "" {
		cfg.Zone = DefaultZone + "."
	}
	if cfg.DefaultTTL == 0 {
		cfg.DefaultTTL = DefaultTTL
	}
	return cfg
}

func normalizeFQDN(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		return ""
	}
	return name + "."
}

func sanitizeID(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	id = strings.Trim(id, "/.")
	id = strings.ReplaceAll(id, ".", "-")
	id = strings.ReplaceAll(id, "/", "-")
	return id
}

func resolveTTL(ttl uint32, cfg Config) uint32 {
	if ttl != 0 {
		return ttl
	}
	cfg = normalizeConfig(cfg)
	return cfg.DefaultTTL
}
