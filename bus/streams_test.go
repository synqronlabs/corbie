package bus

import (
	"maps"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStreamProfilesAreCompleteAndWithinBudget(t *testing.T) {
	for name := range streamProfiles {
		profile, err := StreamProfileForEnvironment(name)
		require.NoError(t, err, name)
		assert.Equal(t, name, profile.Name())
		assert.Positive(t, profile.Replicas())

		specs := StreamSpecifications(profile)
		require.Len(t, specs, len(streamDefinitions))

		var reservedBytes int64
		for _, spec := range specs {
			assert.NotEmpty(t, spec.Name)
			assert.NotEmpty(t, spec.Subjects)
			assert.Equal(t, jetstream.FileStorage, spec.Storage)
			assert.Equal(t, profile.Replicas(), spec.Replicas)
			assert.Positive(t, spec.MaxAge)
			assert.Positive(t, spec.MaxBytes)
			assert.Positive(t, spec.MaxMsgSize)
			assert.LessOrEqual(t, int64(spec.MaxMsgSize), defaultMaxPayload)
			assert.Positive(t, spec.DuplicateWindow)
			assert.Equal(t, jetstream.DiscardNew, spec.Discard)
			assert.Contains(t, []jetstream.RetentionPolicy{jetstream.LimitsPolicy, jetstream.WorkQueuePolicy}, spec.Retention)
			reservedBytes += spec.MaxBytes
		}
		assert.LessOrEqual(t, reservedBytes, profile.fileStoreBudget, name)
	}
}

func TestStreamProfileForEnvironmentSelection(t *testing.T) {
	for _, env := range []string{"", "development", "staging", "Staging"} {
		profile, err := StreamProfileForEnvironment(env)
		require.NoError(t, err, env)
		assert.Equal(t, "development", profile.Name(), env)
		assert.Equal(t, 1, profile.Replicas(), env)
	}

	production, err := StreamProfileForEnvironment("production")
	require.NoError(t, err)
	assert.Equal(t, "production", production.Name())
	assert.Equal(t, 3, production.Replicas())

	_, err = StreamProfileForEnvironment("staging-eu")
	require.Error(t, err)
	assert.ErrorContains(t, err, "no JetStream stream profile")
}

func TestStreamSpecificationsAreImmutable(t *testing.T) {
	profile, err := StreamProfileForEnvironment("production")
	require.NoError(t, err)

	specs := StreamSpecifications(profile)
	require.NotEmpty(t, specs)
	specs[0].Subjects[0] = "changed"

	got, ok := StreamSpecification(profile, specs[0].Name)
	require.True(t, ok)
	assert.NotContains(t, got.Subjects, "changed")
}

func TestStreamMaximumMessageSizesMatchWireContract(t *testing.T) {
	want := map[string]int32{
		RelayStreamName:          int32(miB),
		S3EgressStreamName:       int32(miB),
		MailLedgerStreamName:     int32(miB),
		OutboundScanStreamName:   int32(miB),
		SMTPFeedbackStreamName:   int32(defaultMaxPayload),
		ReconciliationStreamName: int32(miB),
		ClientNotifyStreamName:   int32(miB),
		OutcomesStreamName:       int32(miB),
		EdgeReportsStreamName:    int32(miB),
	}
	for name := range streamProfiles {
		profile, err := StreamProfileForEnvironment(name)
		require.NoError(t, err)
		for _, spec := range StreamSpecifications(profile) {
			assert.Equal(t, want[spec.Name], spec.MaxMsgSize, "%s/%s", name, spec.Name)
		}
	}
}

func TestStreamRetentionPolicies(t *testing.T) {
	profile, err := StreamProfileForEnvironment("production")
	require.NoError(t, err)

	workQueues := map[string]bool{
		RelayStreamName:    true,
		S3EgressStreamName: true,
	}
	for _, spec := range StreamSpecifications(profile) {
		if workQueues[spec.Name] {
			assert.Equal(t, jetstream.WorkQueuePolicy, spec.Retention, spec.Name)
			continue
		}
		assert.Equal(t, jetstream.LimitsPolicy, spec.Retention, "%s is a fan-out or log stream and must keep every message", spec.Name)
	}
}

func TestCheckStreamCompatibilityRejectsRetentionDrift(t *testing.T) {
	profile, err := StreamProfileForEnvironment("staging")
	require.NoError(t, err)
	spec, ok := StreamSpecification(profile, RelayStreamName)
	require.True(t, ok)

	limits := spec.jetStreamConfig()
	limits.Retention = jetstream.LimitsPolicy
	err = CheckStreamCompatibility(spec, limits)
	require.Error(t, err)
	assert.ErrorContains(t, err, "retention=")
}

func TestCheckStreamCompatibilityIgnoresSubjectOrdering(t *testing.T) {
	profile, err := StreamProfileForEnvironment("staging")
	require.NoError(t, err)
	spec, ok := StreamSpecification(profile, SMTPFeedbackStreamName)
	require.True(t, ok)
	actual := spec.jetStreamConfig()
	actual.Subjects[0], actual.Subjects[1] = actual.Subjects[1], actual.Subjects[0]

	require.NoError(t, CheckStreamCompatibility(spec, actual))
}

func TestCheckStreamCompatibilityRejectsMissingSubjectAndPolicyDrift(t *testing.T) {
	profile, err := StreamProfileForEnvironment("staging")
	require.NoError(t, err)
	spec, ok := StreamSpecification(profile, S3EgressStreamName)
	require.True(t, ok)
	actual := spec.jetStreamConfig()
	actual.Subjects = []string{"s3.egress.unexpected"}
	actual.Discard = jetstream.DiscardOld

	err = CheckStreamCompatibility(spec, actual)
	require.Error(t, err)
	require.ErrorContains(t, err, "subjects=")
	require.ErrorContains(t, err, "s3.egress.unexpected")
	require.ErrorContains(t, err, "discard=")
}

func TestCheckStreamCompatibilityRejectsReplicationDrift(t *testing.T) {
	staging, err := StreamProfileForEnvironment("staging")
	require.NoError(t, err)
	production, err := StreamProfileForEnvironment("production")
	require.NoError(t, err)

	stagingSpec, ok := StreamSpecification(staging, RelayStreamName)
	require.True(t, ok)
	productionSpec, ok := StreamSpecification(production, RelayStreamName)
	require.True(t, ok)

	err = CheckStreamCompatibility(stagingSpec, productionSpec.jetStreamConfig())
	require.Error(t, err)
	assert.ErrorContains(t, err, "replicas=")
}

func TestStreamSpecificationSubjectOwnership(t *testing.T) {
	profile, err := StreamProfileForEnvironment("staging")
	require.NoError(t, err)
	spec, ok := StreamSpecification(profile, RelayStreamName)
	require.True(t, ok)
	assert.True(t, specOwnsSubject(spec, RelaySubject))
	assert.False(t, specOwnsSubject(spec, SMTPEgressSubjectPrefix+"pool"))

	poolID := uuid.New()
	pool := PoolStreamSpecification(profile, poolID)
	assert.True(t, specOwnsSubject(pool, PoolSubject(poolID)))
	assert.False(t, specOwnsSubject(pool, PoolSubject(uuid.New())), "a pool stream owns only its own pool's subject")
}

func TestStreamProfileBudgetValidationRejectsIncompleteProfiles(t *testing.T) {
	incomplete := StreamProfile{
		name:            "test",
		replicas:        1,
		fileStoreBudget: 8 * giB,
		egressReserve:   giB,
		maxPools:        defaultMaxPools,
		maxBytes:        map[string]int64{RelayStreamName: giB},
	}
	require.ErrorContains(t, incomplete.validate(), "no byte budget for stream")

	overBudget := StreamProfile{
		name:            "test",
		replicas:        1,
		fileStoreBudget: giB,
		egressReserve:   giB,
		maxPools:        defaultMaxPools,
		maxBytes: map[string]int64{
			RelayStreamName:          2 * giB,
			S3EgressStreamName:       giB,
			MailLedgerStreamName:     giB,
			OutboundScanStreamName:   giB,
			SMTPFeedbackStreamName:   giB,
			ReconciliationStreamName: giB,
			ClientNotifyStreamName:   giB,
			OutcomesStreamName:       giB,
			EdgeReportsStreamName:    giB,
		},
		bucketBytes: edgeBucketBytes,
	}
	require.ErrorContains(t, overBudget.validate(), "file-store budget")

	unknownStream := StreamProfile{
		name:            "test",
		replicas:        1,
		fileStoreBudget: 8 * giB,
		egressReserve:   giB,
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
			"NOT_A_STREAM":           giB,
		},
		bucketBytes: edgeBucketBytes,
	}
	require.ErrorContains(t, unknownStream.validate(), "unknown stream")

	noBuckets := unknownStream
	noBuckets.maxBytes = maps.Clone(unknownStream.maxBytes)
	delete(noBuckets.maxBytes, "NOT_A_STREAM")
	noBuckets.bucketBytes = map[string]int64{EdgeAgentsBucket: miB}
	require.ErrorContains(t, noBuckets.validate(), "no byte budget for bucket")

	noReplicas := StreamProfile{name: "test", replicas: 0, maxBytes: map[string]int64{}}
	require.ErrorContains(t, noReplicas.validate(), "invalid replicas")

	noPools := StreamProfile{name: "test", replicas: 1, fileStoreBudget: 8 * giB, maxBytes: map[string]int64{}}
	assert.ErrorContains(t, noPools.validate(), "no egress reserve")
}

func TestPoolStreamsShareTheEgressReserve(t *testing.T) {
	for name, share := range map[string]int64{"development": 384 * miB, "production": giB} {
		profile, err := StreamProfileForEnvironment(name)
		require.NoError(t, err, name)
		spec := PoolStreamSpecification(profile, uuid.New())
		assert.Equal(t, share, spec.MaxBytes, name)
		assert.Equal(t, jetstream.WorkQueuePolicy, spec.Retention, name)
		assert.Equal(t, jetstream.DiscardNew, spec.Discard, "%s: a full pool rejects at acceptance", name)
		assert.Equal(t, profile.Replicas(), spec.Replicas, name)
	}
}

func TestStreamProfileBudgetTotals(t *testing.T) {
	// Pin the reserved totals so a budget change is a visible test failure. The
	// development profile shares the staging server's 9 GiB file store and the
	// production profile the 24 GiB per-member store. The pool streams' shared
	// egress reserve and the edge buckets are part of the total.
	edge := 64*miB + 16*miB + 16*miB + 256*miB
	want := map[string]int64{
		"development": 8*giB + 256*miB + edge,
		"production":  16*giB + edge,
	}
	for name, expected := range want {
		profile, err := StreamProfileForEnvironment(name)
		require.NoError(t, err, name)

		reserved := profile.egressReserve
		for _, spec := range StreamSpecifications(profile) {
			reserved += spec.MaxBytes
		}
		for _, bucket := range BucketSpecifications(profile) {
			reserved += bucket.MaxBytes
		}
		assert.Equal(t, expected, reserved, name)
		assert.LessOrEqual(t, reserved, profile.fileStoreBudget, name)
	}
}

func TestClientNotifyStreamContract(t *testing.T) {
	// The notification stream deliberately uses Limits retention so age eviction
	// is independent of client acknowledgements: an unacked event is still
	// flushed at MaxAge.
	for profileName, budget := range map[string]int64{
		"development": 256 * miB,
		"production":  512 * miB,
	} {
		profile, err := StreamProfileForEnvironment(profileName)
		require.NoError(t, err, profileName)
		spec, ok := StreamSpecification(profile, ClientNotifyStreamName)
		require.True(t, ok, profileName)

		assert.Equal(t, []string{ClientNotifySubjectWildcard}, spec.Subjects)
		assert.Equal(t, jetstream.LimitsPolicy, spec.Retention)
		assert.Equal(t, 24*time.Hour, spec.MaxAge)
		assert.Equal(t, int32(miB), spec.MaxMsgSize)
		assert.Equal(t, jetstream.DiscardNew, spec.Discard)
		assert.Equal(t, DefaultDuplicateWindow, spec.DuplicateWindow)
		assert.Equal(t, budget, spec.MaxBytes)
	}
}

func TestClientNotifySubjectAndConsumerNaming(t *testing.T) {
	subject := ClientNotifyListenerSubject("t-1", "l-1")
	assert.Equal(t, "tenant.t-1.listener.l-1.events", subject)
	assert.Equal(t, "tenant.t-1.listener.l-1.events.>", ClientNotifyListenerWildcard("t-1", "l-1"))
	assert.Equal(t, "notify-l-1", ClientNotifyDurableName("l-1"))

	// A durable name is embedded in JetStream API subjects, so it must not carry
	// a separator that would split the subject into the wrong tokens.
	assert.NotContains(t, ClientNotifyDurableName("l-1"), ".")
}

func TestClientNotifySubjectsAreOwnedOnlyByTheNotificationStream(t *testing.T) {
	profile, err := StreamProfileForEnvironment("production")
	require.NoError(t, err)

	// A concrete event subject, because ownership is checked against literal
	// subjects rather than wildcard overlap.
	event := ClientNotifyListenerSubject("t-1", "l-1") + ".accepted"

	notify, ok := StreamSpecification(profile, ClientNotifyStreamName)
	require.True(t, ok)
	assert.True(t, specOwnsSubject(notify, event))
	assert.False(t, specOwnsSubject(notify, "mail.events.v1"))

	for _, spec := range StreamSpecifications(profile) {
		if spec.Name == ClientNotifyStreamName {
			continue
		}
		assert.False(t, specOwnsSubject(spec, event), "%s must not own notification subjects", spec.Name)
	}
}

func TestClientNotifyMirrorSpecification(t *testing.T) {
	profile, err := StreamProfileForEnvironment("staging")
	require.NoError(t, err)

	spec, err := ClientNotifyMirrorSpecification(profile, "mxraven")
	require.NoError(t, err)

	origin, ok := StreamSpecification(profile, ClientNotifyStreamName)
	require.True(t, ok)

	assert.Equal(t, ClientNotifyStreamName, spec.Name)
	// A mirror follows its origin and listens on nothing of its own.
	assert.Empty(t, spec.Subjects)
	// The tier copy must not outgrow the stream it follows.
	assert.Equal(t, origin.MaxBytes, spec.MaxBytes)
	assert.Equal(t, origin.MaxAge, spec.MaxAge)
	assert.Equal(t, origin.MaxMsgSize, spec.MaxMsgSize)
	assert.Equal(t, origin.DuplicateWindow, spec.DuplicateWindow)
	assert.Equal(t, origin.Discard, spec.Discard)
	// The tier is one server, so its copy is not replicated the way the hub is.
	assert.Equal(t, 1, spec.Replicas)
	require.NotNil(t, spec.Mirror)
	assert.Equal(t, ClientNotifyStreamName, spec.Mirror.Name)
	require.NotNil(t, spec.Mirror.External)
	assert.Equal(t, "$JS.mxraven.API", spec.Mirror.External.APIPrefix)
	assert.Equal(t, ClientNotifyMirrorDeliverPrefix, spec.Mirror.External.DeliverPrefix)
}

func TestClientNotifyMirrorIsNotAHubStream(t *testing.T) {
	// The hub must not hold the tier's mirror: the two are different JetStream
	// systems, and a mirror in the hub profile would be created by BootstrapStreams
	// on every hub bootstrap.
	for name := range streamProfiles {
		profile, err := StreamProfileForEnvironment(name)
		require.NoError(t, err)
		for _, hubSpec := range StreamSpecifications(profile) {
			assert.Nil(t, hubSpec.Mirror, "%s/%s must not be a mirror", name, hubSpec.Name)
		}
	}
}

func TestClientNotifyMirrorSpecificationRequiresOriginDomain(t *testing.T) {
	profile, err := StreamProfileForEnvironment("staging")
	require.NoError(t, err)
	_, err = ClientNotifyMirrorSpecification(profile, "  ")
	require.Error(t, err)
}

func TestCheckStreamCompatibilityMirrorDrift(t *testing.T) {
	profile, err := StreamProfileForEnvironment("staging")
	require.NoError(t, err)
	spec, err := ClientNotifyMirrorSpecification(profile, "mxraven")
	require.NoError(t, err)

	matching := spec.jetStreamConfig()
	require.NoError(t, CheckStreamCompatibility(spec, matching))

	wrongOrigin := matching
	wrongOrigin.Mirror = &jetstream.StreamSource{Name: spec.Name, External: &jetstream.ExternalStream{
		APIPrefix:     "$JS.other.API",
		DeliverPrefix: ClientNotifyMirrorDeliverPrefix,
	}}
	require.Error(t, CheckStreamCompatibility(spec, wrongOrigin))

	wrongDeliver := matching
	wrongDeliver.Mirror = &jetstream.StreamSource{Name: spec.Name, External: &jetstream.ExternalStream{
		APIPrefix:     spec.Mirror.External.APIPrefix,
		DeliverPrefix: "DELIVER.SOMEWHERE_ELSE",
	}}
	require.Error(t, CheckStreamCompatibility(spec, wrongDeliver))

	// A mirror that copies only part of the origin, or starts somewhere other than
	// the origin head, is drift even though its name and prefixes look right.
	start := time.Now().UTC().Truncate(time.Second)
	for name, drift := range map[string]jetstream.StreamSource{
		"filter subject": {Name: spec.Name, FilterSubject: "tenant.a.listener.b.events.>", External: spec.Mirror.External},
		"start sequence": {Name: spec.Name, OptStartSeq: 12, External: spec.Mirror.External},
		"start time":     {Name: spec.Name, OptStartTime: &start, External: spec.Mirror.External},
		"transforms":     {Name: spec.Name, SubjectTransforms: []jetstream.SubjectTransformConfig{{Source: "a.>", Destination: "b.>"}}, External: spec.Mirror.External},
	} {
		broken := matching
		source := drift
		broken.Mirror = &source
		require.Error(t, CheckStreamCompatibility(spec, broken), name)
	}

	// A transform replaced by another of the same length is drift too, which a count
	// comparison would accept.
	withTransform := spec
	withTransform.Mirror = cloneMirrorSource(spec.Mirror)
	withTransform.Mirror.SubjectTransforms = []jetstream.SubjectTransformConfig{{Source: "a.>", Destination: "b.>"}}
	replaced := withTransform.jetStreamConfig()
	replaced.Mirror.SubjectTransforms = []jetstream.SubjectTransformConfig{{Source: "a.>", Destination: "c.>"}}
	require.Error(t, CheckStreamCompatibility(withTransform, replaced))

	// Both directions are drift: a missing mirror, and a plain stream that grew one.
	absent := matching
	absent.Mirror = nil
	require.Error(t, CheckStreamCompatibility(spec, absent))

	plain, ok := StreamSpecification(profile, ClientNotifyStreamName)
	require.True(t, ok)
	require.Error(t, CheckStreamCompatibility(plain, matching))
}

func TestEdgeKeysMatchTheAgentPermissionFilters(t *testing.T) {
	agentID, tenantID := uuid.New(), uuid.New()
	assert.True(t, subjectMatches("agents."+agentID.String()+".>", AgentConfigKey(agentID)))
	assert.False(t, subjectMatches("agents."+uuid.NewString()+".>", AgentConfigKey(agentID)), "an agent's filter excludes another agent's entry")
	assert.True(t, subjectMatches("holds.>", HoldKey(tenantID)))
	assert.True(t, subjectMatches(OutcomesSubjectWildcard, OutcomeSubject(agentID)))
	assert.True(t, subjectMatches(OutcomesSubjectWildcard, RelayOutcomeSubject))
	assert.True(t, subjectMatches(EdgeReportsSubjectPrefix+">", EdgeReportSubject(agentID)))
	assert.Equal(t, "suppress.t."+tenantID.String()+".abc", TenantSuppressionKey(tenantID, "abc"))
	assert.Equal(t, "suppress.g.abc", GlobalSuppressionKey("abc"))
}

func TestSuppressionRecipientHash(t *testing.T) {
	// The hex SHA-256 of "bob@example.com".
	assert.Equal(t, "5ff860bf1190596c7188ab851db691f0f3169c453936e9e1eba2f9a47f7a0018", SuppressionRecipientHash("bob@example.com"))
}

func TestRelayCredentialsSubjectNamesItsAgent(t *testing.T) {
	agentID := uuid.New()
	got, err := RelayCredentialsAgent(RelayCredentialsSubject(agentID))
	require.NoError(t, err)
	assert.Equal(t, agentID, got)

	for _, subject := range []string{"relay.credentials.", "relay.credentials.edge-1", "outcomes." + agentID.String(), "relay.credentials." + uuid.Nil.String()} {
		_, err := RelayCredentialsAgent(subject)
		assert.Error(t, err, subject)
	}
}
