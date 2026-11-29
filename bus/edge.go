package bus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

// What edge agents publish and read besides their pools' streams (core/docs/design/delivery.md,
// "Edge agents"): outcome events and reports, published under the agent's own ID, and three
// key-value buckets the control plane writes and agents watch. Key shapes follow the subject
// filters of the agent permission table, which is why their parts are separated by dots.
const (
	// OutcomesStreamName holds one DeliveryOutcome per task attempt. It keeps every event for its
	// consumers (outcomes, and the hosted outbound scanner) rather than removing one on its
	// first acknowledgement.
	OutcomesStreamName       = "OUTCOMES"
	OutcomesSubjectWildcard  = "outcomes.>"
	outcomesSubjectPrefix    = "outcomes."
	EdgeReportsStreamName    = "EDGE_REPORTS"
	EdgeReportsSubjectPrefix = "edge.reports."

	// EdgeAgentsBucket holds each agent's EdgeAgentConfig at agents.<agent_id>.config.
	EdgeAgentsBucket = "EDGE_AGENTS"
	// EdgeHoldsBucket holds a TenantHolds at holds.<tenant_id> while the workspace has a hold.
	EdgeHoldsBucket = "EDGE_HOLDS"
	// SuppressionBucket holds a SuppressedRecipient at suppress.g.<sha256> for the global list and
	// suppress.t.<tenant_id>.<sha256> for a workspace's, where <sha256> is the hex SHA-256 of the
	// normalized recipient address.
	SuppressionBucket = "SUPPRESSION"
)

// RelayOutcomeSubject is the subject relay publishes its outcomes to. Agent IDs are UUIDs, so it
// never names an agent's.
const RelayOutcomeSubject = outcomesSubjectPrefix + "relay"

// OutcomeSubject returns the subject an agent publishes its outcomes to.
func OutcomeSubject(agentID uuid.UUID) string { return outcomesSubjectPrefix + agentID.String() }

// An agent requests a smarthost's credentials for one relay task on relay.credentials.<agent_id>,
// a core request the control plane answers in one queue group (core/docs/design/delivery.md,
// "Smarthost relays"). No stream captures it. The agent may publish only on its own subject, so the
// subject names the agent that asked.
const (
	RelayCredentialsSubjectPrefix   = "relay.credentials." //nolint:gosec // G101: a subject name, not a credential.
	RelayCredentialsSubjectWildcard = RelayCredentialsSubjectPrefix + "*"
	RelayCredentialsQueue           = "relaycreds"
)

// RelayCredentialsSubject returns the subject an agent requests relay credentials on.
func RelayCredentialsSubject(agentID uuid.UUID) string {
	return RelayCredentialsSubjectPrefix + agentID.String()
}

// RelayCredentialsAgent returns the agent a credential request's subject names.
func RelayCredentialsAgent(subject string) (uuid.UUID, error) {
	id, ok := strings.CutPrefix(subject, RelayCredentialsSubjectPrefix)
	if !ok {
		return uuid.Nil, fmt.Errorf("bus: %q is not a relay credential subject", subject)
	}
	agentID, err := uuid.Parse(id)
	if err != nil || agentID == uuid.Nil {
		return uuid.Nil, fmt.Errorf("bus: %q does not name an agent", subject)
	}
	return agentID, nil
}

// EdgeReportSubject returns the subject an agent publishes its reports to.
func EdgeReportSubject(agentID uuid.UUID) string {
	return EdgeReportsSubjectPrefix + agentID.String()
}

// AgentConfigKey returns the key of an agent's configuration in EdgeAgentsBucket.
func AgentConfigKey(agentID uuid.UUID) string { return "agents." + agentID.String() + ".config" }

// HoldKey returns the key of a workspace's holds in EdgeHoldsBucket.
func HoldKey(tenantID uuid.UUID) string { return "holds." + tenantID.String() }

// GlobalSuppressionKey returns the key of a recipient on the global suppression list.
func GlobalSuppressionKey(recipientSHA256 string) string { return "suppress.g." + recipientSHA256 }

// TenantSuppressionKey returns the key of a recipient on a workspace's suppression list.
func TenantSuppressionKey(tenantID uuid.UUID, recipientSHA256 string) string {
	return "suppress.t." + tenantID.String() + "." + recipientSHA256
}

// SuppressionRecipientHash returns the <sha256> of a recipient's suppression keys: the hex SHA-256
// of its canonical address (mailaddr.CanonicalString), which is how suppressions are keyed in
// Postgres too.
func SuppressionRecipientHash(canonicalAddress string) string {
	sum := sha256.Sum256([]byte(canonicalAddress))
	return hex.EncodeToString(sum[:])
}

// bucketDefinition is the environment-independent part of a key-value bucket.
type bucketDefinition struct {
	name    string
	history uint8
}

var bucketDefinitions = []bucketDefinition{
	{name: EdgeAgentsBucket, history: 1},
	{name: EdgeHoldsBucket, history: 1},
	{name: SuppressionBucket, history: 1},
}

// BucketSpecifications returns the key-value buckets of the profile, in bootstrap order.
func BucketSpecifications(profile StreamProfile) []jetstream.KeyValueConfig {
	specs := make([]jetstream.KeyValueConfig, 0, len(bucketDefinitions))
	for _, definition := range bucketDefinitions {
		specs = append(specs, jetstream.KeyValueConfig{
			Bucket:   definition.name,
			History:  definition.history,
			MaxBytes: profile.bucketBytes[definition.name],
			Storage:  jetstream.FileStorage,
			Replicas: profile.replicas,
		})
	}
	return specs
}

// BootstrapBuckets creates or updates every key-value bucket of the client's profile. It is for
// bootstrap tooling, not runtime service startup.
func (c *Client) BootstrapBuckets(ctx context.Context) error {
	if c == nil || c.js == nil {
		return fmt.Errorf("messaging: client is nil")
	}
	for _, spec := range BucketSpecifications(c.profile) {
		if _, err := c.js.CreateOrUpdateKeyValue(ctx, spec); err != nil {
			return fmt.Errorf("messaging: bootstrap bucket %q: %w", spec.Bucket, err)
		}
	}
	return nil
}

// edgeStreamDefinitions are the streams agents publish to.
var edgeStreamDefinitions = []streamDefinition{
	{
		name: OutcomesStreamName, subjects: []string{OutcomesSubjectWildcard},
		retention: jetstream.LimitsPolicy, maxAge: 7 * 24 * time.Hour, maxMsgSize: int32(miB), duplicateWindow: DefaultDuplicateWindow, discard: jetstream.DiscardNew,
	},
	{
		name: EdgeReportsStreamName, subjects: []string{EdgeReportsSubjectPrefix + ">"},
		retention: jetstream.LimitsPolicy, maxAge: time.Hour, maxMsgSize: int32(miB), duplicateWindow: time.Minute, discard: jetstream.DiscardNew,
	},
}
