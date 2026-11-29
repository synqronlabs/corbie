package bus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// JetStream stream names and subject prefixes for SMTP egress, webhook
// egress, S3 egress, mail-ledger, and client notification traffic. They are
// part of the cross-service messaging contract; renaming breaks producers and
// consumers.
const (
	// SMTPEgressSubjectPrefix starts each pool's subject; each pool has its own stream (pools.go).
	SMTPEgressSubjectPrefix = "smtp.egress.pool."
	// RelayStreamName holds smarthost relay tasks for the relay service, which delivers them with
	// workspace credentials that edge agents never hold.
	RelayStreamName             = "RELAY"
	RelaySubject                = "relay.smarthost"
	S3EgressStreamName          = "S3_EGRESS"
	S3EgressSubject             = "s3.egress"
	MailLedgerStreamName        = "MAIL_LEDGER"
	MailLedgerSubject           = "mail.events.v1"
	MailLedgerBatchSubject      = "mail.events.v2"
	MailLedgerSubjectWildcard   = "mail.events.>"
	OutboundScanStreamName      = "OUTBOUND_SCAN"
	OutboundScanSubject         = "outbound.scan.requests.v1"
	SMTPFeedbackStreamName      = "SMTP_FEEDBACK"
	SMTPFeedbackSubject         = "feedback.signals.v1"
	SMTPFeedbackRawSubject      = "feedback.reports.v1"
	ReconciliationStreamName    = "RECONCILIATION"
	DNSVerificationSubject      = "dns.verification.requested"
	TenantReconciliationSubject = "identity.tenant.reconcile.requested"
	ClientNotifyStreamName      = "CLIENT_NOTIFY"
	ClientNotifySubjectWildcard = "tenant.*.listener.*.events.>"
	// ClientNotifyMirrorDeliverPrefix is the delivery prefix the client tier's
	// mirror of CLIENT_NOTIFY reads on. The hub's leafnode user has to permit this
	// subject space explicitly, and permissions are checked as the subject crosses
	// the connection, so both sides of the link name the same prefix.
	ClientNotifyMirrorDeliverPrefix = "DELIVER.CLIENT_TIER"
)

// Client notification subject and consumer naming. The stream owns one subject
// per listener and each listener owns one durable pull consumer. tenantID and
// listenerID come from the control plane, and both must stay safe as a NATS
// subject token and as a JetStream consumer name: no '.', '*', '>', or
// whitespace. Consumers are named from the listener ID alone because listener
// IDs are globally unique and the durable name has to be derivable by the
// client tier without a tenant lookup.
const (
	clientNotifySubjectFormat = "tenant.%s.listener.%s.events"
	clientNotifyDurableFormat = "notify-%s"
)

// ClientNotifyListenerSubject returns the notification subject root for one listener.
func ClientNotifyListenerSubject(tenantID, listenerID string) string {
	return fmt.Sprintf(clientNotifySubjectFormat, tenantID, listenerID)
}

// ClientNotifyListenerWildcard returns the subject filter covering one
// listener's notification subjects.
func ClientNotifyListenerWildcard(tenantID, listenerID string) string {
	return ClientNotifyListenerSubject(tenantID, listenerID) + ".>"
}

// ClientNotifyDurableName returns the durable pull-consumer name for one listener.
func ClientNotifyDurableName(listenerID string) string {
	return fmt.Sprintf(clientNotifyDurableFormat, listenerID)
}

const (
	miB = int64(1024 * 1024)
	giB = 1024 * miB

	// defaultMaxPayload is the largest message the NATS servers accept on the
	// wire. Every stream MaxMsgSize must stay at or below this value.
	defaultMaxPayload = 2 * miB
)

// StreamSpec is the complete mutable JetStream configuration owned by the
// bootstrap process. Runtime services only verify these fields.
type StreamSpec struct {
	Name            string
	Subjects        []string
	Storage         jetstream.StorageType
	Retention       jetstream.RetentionPolicy
	Replicas        int
	MaxAge          time.Duration
	MaxBytes        int64
	MaxMsgSize      int32
	DuplicateWindow time.Duration
	Discard         jetstream.DiscardPolicy

	// Mirror is set only for a mirror. A mirror carries no subjects of its own: it
	// follows the one origin stream it names.
	Mirror *jetstream.StreamSource
}

// streamDefinition holds the environment-independent portion of a stream
// specification. Only replication and byte budgets vary between environments.
type streamDefinition struct {
	name            string
	subjects        []string
	retention       jetstream.RetentionPolicy
	maxAge          time.Duration
	maxMsgSize      int32
	duplicateWindow time.Duration
	discard         jetstream.DiscardPolicy
}

// streamDefinitions lists the centrally-owned streams; the edge agents' streams are in edge.go.
var streamDefinitions = append(baseStreamDefinitions, edgeStreamDefinitions...)

var baseStreamDefinitions = []streamDefinition{
	{
		name: RelayStreamName, subjects: []string{RelaySubject},
		retention: jetstream.WorkQueuePolicy, maxAge: 48 * time.Hour, maxMsgSize: int32(miB), duplicateWindow: DefaultDuplicateWindow, discard: jetstream.DiscardNew,
	},
	{
		name: S3EgressStreamName, subjects: []string{S3EgressSubject},
		retention: jetstream.WorkQueuePolicy, maxAge: 7 * 24 * time.Hour, maxMsgSize: int32(miB), duplicateWindow: DefaultDuplicateWindow, discard: jetstream.DiscardNew,
	},
	{
		name: MailLedgerStreamName, subjects: []string{MailLedgerSubjectWildcard},
		maxAge: 30 * 24 * time.Hour, maxMsgSize: int32(miB), duplicateWindow: DefaultDuplicateWindow, discard: jetstream.DiscardNew,
	},
	{
		name: OutboundScanStreamName, subjects: []string{OutboundScanSubject},
		maxAge: 7 * 24 * time.Hour, maxMsgSize: int32(miB), duplicateWindow: DefaultDuplicateWindow, discard: jetstream.DiscardNew,
	},
	{
		name: SMTPFeedbackStreamName, subjects: []string{SMTPFeedbackSubject, SMTPFeedbackRawSubject},
		maxAge: 30 * 24 * time.Hour, maxMsgSize: int32(defaultMaxPayload), duplicateWindow: DefaultDuplicateWindow, discard: jetstream.DiscardNew,
	},
	{
		name: ReconciliationStreamName, subjects: []string{DNSVerificationSubject, TenantReconciliationSubject},
		maxAge: 7 * 24 * time.Hour, maxMsgSize: int32(miB), duplicateWindow: DefaultDuplicateWindow, discard: jetstream.DiscardNew,
	},
	// CLIENT_NOTIFY is a fan-out log for client-visible events, not a work
	// queue: Limits retention is what gives the 24 hour flush behavior, because
	// MaxAge evicts an event whether or not a client acknowledged it. Acks stop
	// redelivery only.
	{
		name: ClientNotifyStreamName, subjects: []string{ClientNotifySubjectWildcard},
		maxAge: 24 * time.Hour, maxMsgSize: int32(miB), duplicateWindow: DefaultDuplicateWindow, discard: jetstream.DiscardNew,
	},
}

func streamDefinitionByName(name string) (streamDefinition, bool) {
	name = strings.TrimSpace(name)
	for _, definition := range streamDefinitions {
		if definition.name == name {
			return definition, true
		}
	}
	return streamDefinition{}, false
}

// StreamProfile is the environment-specific portion of the JetStream contract:
// stream replication factor and per-stream byte budgets. Stream subjects,
// retention policy and ages, message sizes, de-duplication windows, and discard
// policy are identical in every environment.
//
// Profiles are obtained from StreamProfileForEnvironment and are safe to share.
type StreamProfile struct {
	name            string
	replicas        int
	fileStoreBudget int64
	maxBytes        map[string]int64
	// egressReserve is the byte budget every pool stream shares; each of maxPools pools gets an
	// equal part of it.
	egressReserve int64
	maxPools      int
	// bucketBytes is each key-value bucket's byte budget.
	bucketBytes map[string]int64
}

type streamProfileValues struct {
	replicas        int
	fileStoreBudget int64
	maxBytes        map[string]int64
	egressReserve   int64
	maxPools        int
	bucketBytes     map[string]int64
}

// streamProfiles holds the closed set of supported sizing contracts. The
// development profile matches the staging server: one replica on a 9 GiB
// file store. The production profile matches the three-member production
// cluster: three replicas on a 24 GiB file store per member.
// edgeBucketBytes is the same in every profile: the buckets hold one small entry per agent, held
// workspace, or suppressed recipient.
var edgeBucketBytes = map[string]int64{
	EdgeAgentsBucket:  16 * miB,
	EdgeHoldsBucket:   16 * miB,
	SuppressionBucket: 256 * miB,
}

// defaultMaxPools is how many pool streams share a profile's egress reserve.
const defaultMaxPools = 8

var streamProfiles = map[string]streamProfileValues{
	"development": {
		replicas:        1,
		fileStoreBudget: 9 * giB,
		egressReserve:   3 * giB,
		maxPools:        defaultMaxPools,
		maxBytes: map[string]int64{
			RelayStreamName:          giB,
			S3EgressStreamName:       giB,
			MailLedgerStreamName:     giB,
			OutboundScanStreamName:   giB,
			SMTPFeedbackStreamName:   512 * miB,
			ReconciliationStreamName: 256 * miB,
			ClientNotifyStreamName:   256 * miB,
			OutcomesStreamName:       256 * miB,
			EdgeReportsStreamName:    64 * miB,
		},
		bucketBytes: edgeBucketBytes,
	},
	"production": {
		replicas:        3,
		fileStoreBudget: 24 * giB,
		egressReserve:   8 * giB,
		maxPools:        defaultMaxPools,
		maxBytes: map[string]int64{
			RelayStreamName:          giB,
			S3EgressStreamName:       giB,
			MailLedgerStreamName:     2 * giB,
			OutboundScanStreamName:   giB,
			SMTPFeedbackStreamName:   giB,
			ReconciliationStreamName: 512 * miB,
			ClientNotifyStreamName:   512 * miB,
			OutcomesStreamName:       giB,
			EdgeReportsStreamName:    64 * miB,
		},
		bucketBytes: edgeBucketBytes,
	},
}

// StreamProfileForEnvironment resolves the JetStream sizing contract for env.
// Development and staging share a single-replica profile; only production
// scales replication. Unknown environments are rejected rather than silently
// defaulting to a smaller or larger contract.
func StreamProfileForEnvironment(env string) (StreamProfile, error) {
	normalized := strings.ToLower(strings.TrimSpace(env))
	switch normalized {
	case "", "development", "staging":
		normalized = "development"
	}
	values, ok := streamProfiles[normalized]
	if !ok {
		return StreamProfile{}, fmt.Errorf("messaging: no JetStream stream profile for environment %q", env)
	}
	profile := StreamProfile{
		name:            normalized,
		replicas:        values.replicas,
		fileStoreBudget: values.fileStoreBudget,
		maxBytes:        values.maxBytes,
		egressReserve:   values.egressReserve,
		maxPools:        values.maxPools,
		bucketBytes:     values.bucketBytes,
	}
	if err := profile.validate(); err != nil {
		return StreamProfile{}, err
	}
	return profile, nil
}

// Name reports the resolved profile name.
func (p StreamProfile) Name() string { return p.name }

// Replicas reports the stream replication factor.
func (p StreamProfile) Replicas() int { return p.replicas }

// validate enforces the profile invariants that keep stream budgets complete
// and inside the file-store ceiling.
func (p StreamProfile) validate() error {
	if p.replicas < 1 {
		return fmt.Errorf("messaging: stream profile %q has invalid replicas %d", p.name, p.replicas)
	}
	if p.maxPools < 1 || p.egressReserve/int64(max(p.maxPools, 1)) <= 0 {
		return fmt.Errorf("messaging: stream profile %q has no egress reserve to share among %d pools", p.name, p.maxPools)
	}
	reserved := p.egressReserve
	for _, definition := range streamDefinitions {
		budget, ok := p.maxBytes[definition.name]
		if !ok || budget <= 0 {
			return fmt.Errorf("messaging: stream profile %q has no byte budget for stream %q", p.name, definition.name)
		}
		reserved += budget
	}
	for _, definition := range bucketDefinitions {
		budget, ok := p.bucketBytes[definition.name]
		if !ok || budget <= 0 {
			return fmt.Errorf("messaging: stream profile %q has no byte budget for bucket %q", p.name, definition.name)
		}
		reserved += budget
	}
	if reserved > p.fileStoreBudget {
		return fmt.Errorf("messaging: stream profile %q reserves %d bytes above its %d byte file-store budget",
			p.name, reserved, p.fileStoreBudget)
	}
	for name := range p.maxBytes {
		if _, ok := streamDefinitionByName(name); !ok {
			return fmt.Errorf("messaging: stream profile %q budgets unknown stream %q", p.name, name)
		}
	}
	return nil
}

// specifications expands the profile into complete stream specifications in
// deterministic bootstrap order.
func (p StreamProfile) specifications() []StreamSpec {
	specs := make([]StreamSpec, 0, len(streamDefinitions))
	for _, definition := range streamDefinitions {
		specs = append(specs, StreamSpec{
			Name:            definition.name,
			Subjects:        slices.Clone(definition.subjects),
			Storage:         jetstream.FileStorage,
			Retention:       definition.retention,
			Replicas:        p.replicas,
			MaxAge:          definition.maxAge,
			MaxBytes:        p.maxBytes[definition.name],
			MaxMsgSize:      definition.maxMsgSize,
			DuplicateWindow: definition.duplicateWindow,
			Discard:         definition.discard,
		})
	}
	return specs
}

// StreamSpecifications returns a deep copy in deterministic bootstrap order.
func StreamSpecifications(profile StreamProfile) []StreamSpec {
	specs := profile.specifications()
	result := make([]StreamSpec, len(specs))
	for i, spec := range specs {
		result[i] = cloneStreamSpec(spec)
	}
	return result
}

// StreamSpecification returns a copy of the specification for name.
func StreamSpecification(profile StreamProfile, name string) (StreamSpec, bool) {
	name = strings.TrimSpace(name)
	for _, spec := range profile.specifications() {
		if spec.Name == name {
			return cloneStreamSpec(spec), true
		}
	}
	return StreamSpec{}, false
}

// ClientNotifyMirrorSpecification returns the client tier's mirror of
// CLIENT_NOTIFY on the hub.
//
// It is deliberately outside the profile's stream list: a mirror belongs to the
// client tier, which is a separate JetStream system across a leafnode, and the hub
// must never hold one.
//
// A mirror follows exactly one origin stream and carries no subjects of its own, so
// the origin is named by domain: a request that omits the domain is answered by the
// tier itself instead of crossing the link. Retention and the byte budget are the
// hub's own CLIENT_NOTIFY contract, so the tier copy cannot outgrow the stream it
// follows. Replicas are one because the tier is a single server, while the profile's
// replica count describes the hub cluster.
func ClientNotifyMirrorSpecification(profile StreamProfile, originDomain string) (StreamSpec, error) {
	originDomain = strings.TrimSpace(originDomain)
	if originDomain == "" {
		return StreamSpec{}, fmt.Errorf("messaging: mirror origin domain is required")
	}
	definition, ok := streamDefinitionByName(ClientNotifyStreamName)
	if !ok {
		return StreamSpec{}, fmt.Errorf("messaging: no stream definition for %s", ClientNotifyStreamName)
	}
	maxBytes, ok := profile.maxBytes[definition.name]
	if !ok {
		return StreamSpec{}, fmt.Errorf("messaging: profile %q has no budget for %s", profile.name, definition.name)
	}
	return StreamSpec{
		Name:            definition.name,
		Storage:         jetstream.FileStorage,
		Retention:       definition.retention,
		Replicas:        1,
		MaxAge:          definition.maxAge,
		MaxBytes:        maxBytes,
		MaxMsgSize:      definition.maxMsgSize,
		DuplicateWindow: definition.duplicateWindow,
		Discard:         definition.discard,
		Mirror: &jetstream.StreamSource{
			Name: definition.name,
			External: &jetstream.ExternalStream{
				APIPrefix:     "$JS." + originDomain + ".API",
				DeliverPrefix: ClientNotifyMirrorDeliverPrefix,
			},
		},
	}, nil
}

// BootstrapStreams creates or updates every centrally-owned stream for the
// client's stream profile. It is for dedicated bootstrap tooling, not runtime
// service startup.
func (c *Client) BootstrapStreams(ctx context.Context) error {
	if err := c.ValidateServerLimit(); err != nil {
		return err
	}
	for _, spec := range StreamSpecifications(c.profile) {
		if err := c.BootstrapStream(ctx, spec.Name); err != nil {
			return err
		}
	}
	return nil
}

// BootstrapStream creates or updates one centrally-owned stream.
func (c *Client) BootstrapStream(ctx context.Context, name string) error {
	if c == nil || c.js == nil {
		return fmt.Errorf("messaging: client is nil")
	}
	if err := c.ValidateServerLimit(); err != nil {
		return err
	}
	spec, ok := StreamSpecification(c.profile, name)
	if !ok {
		return fmt.Errorf("messaging: unknown stream %q", name)
	}
	if _, err := c.js.CreateOrUpdateStream(ctx, spec.jetStreamConfig()); err != nil {
		return fmt.Errorf("messaging: bootstrap stream %q: %w", spec.Name, err)
	}
	return nil
}

// BootstrapMirror creates or updates a mirror specification and verifies the
// result against it. It is separate from BootstrapStreams because a mirror belongs
// to the client tier rather than to the hub: the client must be connected to that
// tier, and a mirror carries no subjects to verify.
func (c *Client) BootstrapMirror(ctx context.Context, spec StreamSpec) error {
	if c == nil || c.js == nil {
		return fmt.Errorf("messaging: client is nil")
	}
	if spec.Mirror == nil {
		return fmt.Errorf("messaging: stream %q is not a mirror", spec.Name)
	}
	if spec.Mirror.External == nil || strings.TrimSpace(spec.Mirror.External.APIPrefix) == "" {
		return fmt.Errorf("messaging: mirror %q has no origin api prefix", spec.Name)
	}
	// The tier has to accept the same message sizes as the hub, or a replicated
	// event would be rejected by the copy that clients read from.
	if err := c.ValidateServerLimit(); err != nil {
		return err
	}
	stream, err := c.js.CreateOrUpdateStream(ctx, spec.jetStreamConfig())
	if err != nil {
		return fmt.Errorf("messaging: bootstrap mirror %q: %w", spec.Name, err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return fmt.Errorf("messaging: read back mirror %q: %w", spec.Name, err)
	}
	if err := CheckStreamCompatibility(spec, info.Config); err != nil {
		return fmt.Errorf("messaging: mirror %q does not match its specification: %w", spec.Name, err)
	}
	return nil
}

// StreamProfile returns the JetStream sizing contract this client verifies and
// bootstraps against.
func (c *Client) StreamProfile() StreamProfile {
	if c == nil {
		return StreamProfile{}
	}
	return c.profile
}

// ValidateServerLimit verifies that the connected server accepts every message
// size in the client's stream profile. A stream MaxMsgSize above the server
// max_payload would abort publishes at runtime, so it is rejected at connect.
func (c *Client) ValidateServerLimit() error {
	if c == nil || c.nc == nil {
		return fmt.Errorf("messaging: client is nil")
	}
	maxPayload := c.nc.MaxPayload()
	for _, spec := range StreamSpecifications(c.profile) {
		if int64(spec.MaxMsgSize) > maxPayload {
			return fmt.Errorf("messaging: stream %q requires %d byte messages but the server max_payload is %d bytes",
				spec.Name, spec.MaxMsgSize, maxPayload)
		}
	}
	return nil
}

// VerifyStream verifies that an existing stream matches its central
// specification and owns any subjects required by the caller. It never creates
// or updates server state.
func (c *Client) VerifyStream(ctx context.Context, name string, requiredSubjects ...string) error {
	if c == nil || c.js == nil {
		return fmt.Errorf("messaging: client is nil")
	}
	spec, ok := StreamSpecification(c.profile, name)
	if !ok {
		return fmt.Errorf("messaging: unknown stream %q", name)
	}
	for _, subject := range requiredSubjects {
		if !specOwnsSubject(spec, subject) {
			return fmt.Errorf("messaging: stream %q specification does not own required subject %q", spec.Name, subject)
		}
	}
	stream, err := c.js.Stream(ctx, spec.Name)
	if err != nil {
		return fmt.Errorf("messaging: load stream %q: %w", spec.Name, err)
	}
	info, err := stream.Info(ctx)
	if err != nil {
		return fmt.Errorf("messaging: inspect stream %q: %w", spec.Name, err)
	}
	if err := CheckStreamCompatibility(spec, info.Config); err != nil {
		return fmt.Errorf("messaging: stream %q is incompatible: %w", spec.Name, err)
	}
	return nil
}

func specOwnsSubject(spec StreamSpec, subject string) bool {
	subject = strings.TrimSpace(subject)
	for _, owned := range spec.Subjects {
		if owned == subject || (!strings.ContainsAny(subject, "*>") && subjectMatches(owned, subject)) {
			return true
		}
	}
	return false
}

func subjectMatches(pattern, subject string) bool {
	patternTokens := strings.Split(pattern, ".")
	subjectTokens := strings.Split(subject, ".")
	for i, token := range patternTokens {
		if token == ">" {
			return i < len(subjectTokens)
		}
		if i >= len(subjectTokens) || (token != "*" && token != subjectTokens[i]) {
			return false
		}
	}
	return len(patternTokens) == len(subjectTokens)
}

// CheckStreamCompatibility compares all centrally-owned stream fields.
func CheckStreamCompatibility(spec StreamSpec, actual jetstream.StreamConfig) error {
	expectedSubjects := slices.Clone(spec.Subjects)
	actualSubjects := slices.Clone(actual.Subjects)
	slices.Sort(expectedSubjects)
	slices.Sort(actualSubjects)

	var differences []string
	if !slices.Equal(expectedSubjects, actualSubjects) {
		differences = append(differences, fmt.Sprintf("subjects=%v, want %v", actualSubjects, expectedSubjects))
	}
	if actual.Storage != spec.Storage {
		differences = append(differences, fmt.Sprintf("storage=%v, want %v", actual.Storage, spec.Storage))
	}
	if actual.Retention != spec.Retention {
		differences = append(differences, fmt.Sprintf("retention=%v, want %v", actual.Retention, spec.Retention))
	}
	if actual.Replicas != spec.Replicas {
		differences = append(differences, fmt.Sprintf("replicas=%d, want %d", actual.Replicas, spec.Replicas))
	}
	if actual.MaxAge != spec.MaxAge {
		differences = append(differences, fmt.Sprintf("max_age=%s, want %s", actual.MaxAge, spec.MaxAge))
	}
	if actual.MaxBytes != spec.MaxBytes {
		differences = append(differences, fmt.Sprintf("max_bytes=%d, want %d", actual.MaxBytes, spec.MaxBytes))
	}
	if actual.MaxMsgSize != spec.MaxMsgSize {
		differences = append(differences, fmt.Sprintf("max_msg_size=%d, want %d", actual.MaxMsgSize, spec.MaxMsgSize))
	}
	if actual.Duplicates != spec.DuplicateWindow {
		differences = append(differences, fmt.Sprintf("duplicate_window=%s, want %s", actual.Duplicates, spec.DuplicateWindow))
	}
	if actual.Discard != spec.Discard {
		differences = append(differences, fmt.Sprintf("discard=%v, want %v", actual.Discard, spec.Discard))
	}
	differences = append(differences, mirrorDifferences(spec.Mirror, actual.Mirror)...)
	if len(differences) != 0 {
		return fmt.Errorf("%s", strings.Join(differences, "; "))
	}
	return nil
}

// mirrorDifferences compares the mirror half of a stream configuration. A plain
// stream has no mirror, and a mirror is defined by the origin it follows rather
// than by subjects, so both directions are real drift.
func mirrorDifferences(expected, actual *jetstream.StreamSource) []string {
	switch {
	case expected == nil && actual == nil:
		return nil
	case expected == nil:
		return []string{fmt.Sprintf("mirror=%s, want none", actual.Name)}
	case actual == nil:
		return []string{fmt.Sprintf("mirror=absent, want %s", expected.Name)}
	}
	var differences []string
	if actual.Name != expected.Name {
		differences = append(differences, fmt.Sprintf("mirror origin=%s, want %s", actual.Name, expected.Name))
	}
	if expected.External == nil {
		if actual.External != nil {
			differences = append(differences, "mirror api prefix is set, want none")
		}
		return differences
	}
	if actual.External == nil {
		return append(differences, "mirror api prefix=absent, want the origin domain")
	}
	if actual.External.APIPrefix != expected.External.APIPrefix {
		differences = append(differences, fmt.Sprintf("mirror api prefix=%s, want %s", actual.External.APIPrefix, expected.External.APIPrefix))
	}
	if actual.External.DeliverPrefix != expected.External.DeliverPrefix {
		differences = append(differences, fmt.Sprintf("mirror deliver prefix=%s, want %s", actual.External.DeliverPrefix, expected.External.DeliverPrefix))
	}
	// The remaining source fields decide which part of the origin is copied. A mirror
	// that passes the name and prefix checks but filters, transforms, or starts
	// somewhere else is silently missing part of the window, so a value the
	// specification does not set is drift rather than a detail.
	if actual.FilterSubject != expected.FilterSubject {
		differences = append(differences, fmt.Sprintf("mirror filter subject=%q, want %q", actual.FilterSubject, expected.FilterSubject))
	}
	if actual.OptStartSeq != expected.OptStartSeq {
		differences = append(differences, fmt.Sprintf("mirror start sequence=%d, want %d", actual.OptStartSeq, expected.OptStartSeq))
	}
	// A server may report an unset start time as the zero time rather than omitting
	// it, so compare the effective values.
	actualStart, expectedStart := effectiveStartTime(actual.OptStartTime), effectiveStartTime(expected.OptStartTime)
	if !actualStart.Equal(expectedStart) {
		differences = append(differences, fmt.Sprintf("mirror start time=%s, want %s", actualStart, expectedStart))
	}
	if !slices.Equal(actual.SubjectTransforms, expected.SubjectTransforms) {
		differences = append(differences, fmt.Sprintf("mirror subject transforms=%v, want %v", actual.SubjectTransforms, expected.SubjectTransforms))
	}
	return differences
}

func effectiveStartTime(start *time.Time) time.Time {
	if start == nil {
		return time.Time{}
	}
	return start.UTC()
}

func (s StreamSpec) jetStreamConfig() jetstream.StreamConfig {
	return jetstream.StreamConfig{
		Name:       s.Name,
		Subjects:   slices.Clone(s.Subjects),
		Storage:    s.Storage,
		Retention:  s.Retention,
		Replicas:   s.Replicas,
		MaxAge:     s.MaxAge,
		MaxBytes:   s.MaxBytes,
		MaxMsgSize: s.MaxMsgSize,
		Duplicates: s.DuplicateWindow,
		Discard:    s.Discard,
		Mirror:     cloneMirrorSource(s.Mirror),
	}
}

func cloneMirrorSource(source *jetstream.StreamSource) *jetstream.StreamSource {
	if source == nil {
		return nil
	}
	cloned := *source
	if source.External != nil {
		external := *source.External
		cloned.External = &external
	}
	return &cloned
}

func cloneStreamSpec(spec StreamSpec) StreamSpec {
	spec.Subjects = slices.Clone(spec.Subjects)
	spec.Mirror = cloneMirrorSource(spec.Mirror)
	return spec
}
