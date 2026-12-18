// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"corbie.sh/routing/runtime/routingtest"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/synqronlabs/raven/mail"
	ravenserver "github.com/synqronlabs/raven/server"
	"github.com/synqronlabs/raven/spf"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracetest "go.opentelemetry.io/otel/sdk/trace/tracetest"

	"corbie.sh/config"
	"corbie.sh/mail/feedbacktoken"
	"corbie.sh/mail/mailfacts"
	mailpolicy "corbie.sh/routing/policy"
	routingruntime "corbie.sh/routing/runtime"
	"corbie.sh/rspamd"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func TestSMTPServerConfigUsesResolvedMessageLimit(t *testing.T) {
	tests := []struct {
		name       string
		configured int64
		want       int64
	}{
		{name: "default", want: config.DefaultSMTPMTAMaxMessageBytes},
		{name: "custom", configured: 8 * 1024 * 1024, want: 8 * 1024 * 1024},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolved, err := config.ResolveSMTPMTA(config.SMTPMTA{
				Domain: "mx.example.test",
				RateLimits: config.SMTPMTARateLimits{
					MaxMessageBytes: tt.configured,
				},
			})
			require.NoError(t, err)

			serverCfg := smtpServerConfig(resolved, &tls.Config{}, slog.Default())
			assert.Equal(t, tt.want, serverCfg.MaxMessageBytes)
		})
	}
}

func TestSessionRcptAcceptsVerifiedInboundRoute(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	verified := true
	route := db.InboundRoute{
		TenantID:      uuid.New(),
		MtaListenerID: uuid.New(),
		DomainName:    "example.test",
		IsVerified:    &verified,
	}
	queries.EXPECT().GetInboundRouteByDomain(mock.Anything, "example.test").Return(route, nil).Once()

	sess := newTestSession(queries)
	err := sess.Rcpt("User@Example.Test", nil)
	require.NoError(t, err)
	require.Len(t, sess.acceptedRecipients, 1)
	assert.Equal(t, "User@Example.Test", sess.acceptedRecipients[0].address)
	assert.Equal(t, route.DomainName, sess.acceptedRecipients[0].route.DomainName)
	assert.Equal(t, route.MtaListenerID, sess.acceptedRecipients[0].route.MtaListenerID)
}

func TestSessionRcptRejectsSuspendedTenant(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	tenantID := uuid.New()
	verified := true
	route := db.InboundRoute{
		TenantID:      tenantID,
		MtaListenerID: uuid.New(),
		DomainName:    "example.test",
		IsVerified:    &verified,
	}
	queries.EXPECT().GetInboundRouteByDomain(mock.Anything, "example.test").Return(route, nil).Once()
	queries.EXPECT().GetTenantHolds(mock.Anything, tenantID).Return(db.GetTenantHoldsRow{Access: true}, nil).Once()

	sess := newTestSession(queries)
	sess.tenantState = queries
	err := sess.Rcpt("user@example.test", nil)
	require.Error(t, err)

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 7, 1}, smtpErr.EnhancedCode)
	assert.Equal(t, "tenant suspended", smtpErr.Message)
	assert.Empty(t, sess.acceptedRecipients)
}

func TestSessionRcptDefersWhenTenantSuspensionCheckFails(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	tenantID := uuid.New()
	verified := true
	route := db.InboundRoute{
		TenantID:      tenantID,
		MtaListenerID: uuid.New(),
		DomainName:    "example.test",
		IsVerified:    &verified,
	}
	queries.EXPECT().GetInboundRouteByDomain(mock.Anything, "example.test").Return(route, nil).Once()
	queries.EXPECT().GetTenantHolds(mock.Anything, tenantID).Return(db.GetTenantHoldsRow{}, errors.New("database unavailable")).Once()

	sess := newTestSession(queries)
	sess.tenantState = queries
	err := sess.Rcpt("user@example.test", nil)
	require.Error(t, err)

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 3, 0}, smtpErr.EnhancedCode)
	assert.Equal(t, "unable to verify tenant state", smtpErr.Message)
	assert.Empty(t, sess.acceptedRecipients)
}

func TestSessionRcptRejectsUnknownInboundRoute(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetInboundRouteByDomain(mock.Anything, "missing.test").Return(db.InboundRoute{}, pgx.ErrNoRows).Once()

	err := newTestSession(queries).Rcpt("user@missing.test", nil)
	require.Error(t, err)

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 1, 1}, smtpErr.EnhancedCode)
	assert.Equal(t, "recipient domain not served here", smtpErr.Message)
}

func TestSessionRcptAcceptsFeedbackTokenAtIssuedAddress(t *testing.T) {
	token := "kid.nonce.sig"
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetFeedbackDeliveryRefByTokenHash(mock.Anything, feedbacktoken.DeliveryTokenHash(token)).
		Return(db.FeedbackDeliveryRef{BounceAddress: "b+" + token + "@bounces.example.test"}, nil).Once()

	sess := newTestSession(queries)
	err := sess.Rcpt("b+"+token+"@BOUNCES.EXAMPLE.TEST", nil)
	require.NoError(t, err)
	require.Len(t, sess.acceptedRecipients, 1)
	assert.True(t, sess.acceptedRecipients[0].feedback)
}

func TestSessionRcptRejectsFeedbackTokenAtDifferentDomain(t *testing.T) {
	token := "kid.nonce.sig"
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetFeedbackDeliveryRefByTokenHash(mock.Anything, feedbacktoken.DeliveryTokenHash(token)).
		Return(db.FeedbackDeliveryRef{BounceAddress: "b+" + token + "@bounces.example.test"}, nil).Once()

	sess := newTestSession(queries)
	err := sess.Rcpt("b+"+token+"@unrelated.example", nil)
	require.Error(t, err)

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 1, 1}, smtpErr.EnhancedCode)
	assert.Equal(t, "invalid or expired feedback recipient", smtpErr.Message)
	assert.Empty(t, sess.acceptedRecipients)
}

func TestSessionRcptReportsUnverifiedInboundRouteAsUnserved(t *testing.T) {
	queries := dbmocks.NewMockQuerier(t)
	verified := false
	queries.EXPECT().GetInboundRouteByDomain(mock.Anything, "pending.test").Return(db.InboundRoute{
		TenantID:      uuid.New(),
		MtaListenerID: uuid.New(),
		DomainName:    "pending.test",
		IsVerified:    &verified,
	}, nil).Once()

	err := newTestSession(queries).Rcpt("user@pending.test", nil)
	require.Error(t, err)

	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 1, 1}, smtpErr.EnhancedCode)
	assert.Equal(t, "recipient domain not served here", smtpErr.Message)
}

func TestResolveRecipientContextsUsesProvidedParentContext(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() {
		require.NoError(t, provider.Shutdown(context.Background()))
	}()

	listenerID := uuid.New()
	tenantID := uuid.New()
	verified := true
	routes := dbmocks.NewMockQuerier(t)
	routes.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		TenantID:     tenantID,
		ListenerType: "mta",
	}, nil).Once()

	sess := &session{
		logger:    slog.New(slog.DiscardHandler),
		tracer:    provider.Tracer("smtp-mta-test"),
		ctx:       context.Background(),
		sessionID: uuid.New().String(),
		domain:    "mx.example.test",
		routes:    routes,
		evaluator: routingtest.Default{},
		bodyType:  ravenserver.Body7Bit,
		acceptedRecipients: []acceptedRecipient{{
			address: "user@example.test",
			route: db.InboundRoute{
				TenantID:      tenantID,
				MtaListenerID: listenerID,
				DomainName:    "example.test",
				IsVerified:    &verified,
			},
		}},
	}

	parentCtx, parentSpan := sess.startSpan("smtp.mta.data")
	scans, err := sess.startRecipientScans(parentCtx, fileMessageSource{})
	require.NoError(t, err)
	defer scans.stop()
	_, err = sess.resolveRecipientContexts(parentCtx, scans, messageFacts{})
	parentSpan.End()
	require.NoError(t, err)

	spans := exporter.GetSpans()
	require.Len(t, spans, 2)
	spanByName := make(map[string]tracetest.SpanStub, len(spans))
	for _, span := range spans {
		spanByName[span.Name] = span
	}

	dataSpan, ok := spanByName["smtp.mta.data"]
	require.True(t, ok)
	contextSpan, ok := spanByName["smtp.mta.resolve_recipient_contexts"]
	require.True(t, ok)
	assert.Equal(t, dataSpan.SpanContext.SpanID(), contextSpan.Parent.SpanID())
}

func TestSessionMailTracksDeliveryBy(t *testing.T) {
	sess := &session{
		logger: slog.New(slog.DiscardHandler),
		ctx:    context.Background(),
	}

	err := sess.Mail("sender@example.test", &ravenserver.MailOptions{
		Body:       ravenserver.Body8BitMIME,
		UTF8:       true,
		RequireTLS: true,
		DeliveryBy: &ravenserver.DeliveryBy{
			Seconds: 600,
			Mode:    ravenserver.DeliveryByModeReturn,
			Trace:   true,
		},
		Return:     ravenserver.DSNReturnHeaders,
		EnvelopeID: "envid-123",
	})
	require.NoError(t, err)
	require.NotNil(t, sess.deliveryBy)
	assert.Equal(t, ravenserver.Body8BitMIME, sess.bodyType)
	assert.True(t, sess.requiresUTF8)
	assert.True(t, sess.requireTLS)
	assert.EqualValues(t, 600, sess.deliveryBy.Seconds)
	assert.Equal(t, ravenserver.DeliveryByModeReturn, sess.deliveryBy.Mode)
	assert.True(t, sess.deliveryBy.Trace)
	assert.Equal(t, ravenserver.DSNReturnHeaders, sess.dsnReturn)
	assert.Equal(t, "envid-123", sess.dsnEnvelopeID)

	sess.Reset()
	assert.Nil(t, sess.deliveryBy)
}

func TestMTAMetricsRecordLifecycleAndTaskMix(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	metrics, err := newMetrics(provider.Meter("test"))
	require.NoError(t, err)

	ctx := context.Background()
	metrics.addActiveSession(ctx, 1)
	metrics.recordCommand(ctx, "rcpt", 25*time.Millisecond, "rejected", "unknown_route_domain")
	metrics.recordAcceptedMessage(ctx, 4096, 3, 2)
	metrics.recordEgressTaskCount(ctx, "relay", 2)
	metrics.recordEgressTaskCount(ctx, "webhook", 1)
	metrics.recordContextOutcome(ctx, "suppressed", actionDrop, true)
	metrics.recordContextOutcome(ctx, "delivered", actionRelay, false)
	metrics.recordRspamdScan(ctx, "success")
	metrics.recordRspamdScan(ctx, "error")

	rm := collectMetrics(t, reader)
	active := int64SumMetric(t, rm, metricActiveSessions)
	assert.Len(t, active.DataPoints, 1)
	assert.EqualValues(t, 1, active.DataPoints[0].Value)

	acceptedMessages := int64SumMetric(t, rm, metricAcceptedMessages)
	assert.Len(t, acceptedMessages.DataPoints, 1)
	assert.EqualValues(t, 1, acceptedMessages.DataPoints[0].Value)

	commandTotals := int64SumMetric(t, rm, metricCommandTotal)
	assert.Len(t, commandTotals.DataPoints, 1)
	assert.EqualValues(t, 1, commandTotals.DataPoints[0].Value)
	testCommandAttr, ok := commandTotals.DataPoints[0].Attributes.Value(attribute.Key("command"))
	require.True(t, ok)
	assert.Equal(t, "RCPT", testCommandAttr.AsString())
	testOutcomeAttr, ok := commandTotals.DataPoints[0].Attributes.Value(attribute.Key("outcome"))
	require.True(t, ok)
	assert.Equal(t, "rejected", testOutcomeAttr.AsString())
	testReasonAttr, ok := commandTotals.DataPoints[0].Attributes.Value(attribute.Key("reason"))
	require.True(t, ok)
	assert.Equal(t, "unknown_route_domain", testReasonAttr.AsString())

	commandDurations := float64HistogramMetric(t, rm, metricCommandDuration)
	assert.Len(t, commandDurations.DataPoints, 1)
	assert.EqualValues(t, 1, commandDurations.DataPoints[0].Count)
	assert.InDelta(t, 0.025, commandDurations.DataPoints[0].Sum, 1e-9, "seconds")

	messageSizes := int64HistogramMetric(t, rm, metricAcceptedMsgSize)
	assert.Len(t, messageSizes.DataPoints, 1)
	assert.EqualValues(t, 1, messageSizes.DataPoints[0].Count)
	assert.EqualValues(t, 4096, messageSizes.DataPoints[0].Sum)

	recipientCounts := int64HistogramMetric(t, rm, metricRecipientCount)
	assert.Len(t, recipientCounts.DataPoints, 1)
	assert.EqualValues(t, 1, recipientCounts.DataPoints[0].Count)
	assert.EqualValues(t, 3, recipientCounts.DataPoints[0].Sum)

	contextCounts := int64HistogramMetric(t, rm, metricContextCount)
	assert.Len(t, contextCounts.DataPoints, 1)
	assert.EqualValues(t, 1, contextCounts.DataPoints[0].Count)
	assert.EqualValues(t, 2, contextCounts.DataPoints[0].Sum)

	egressTasks := int64SumMetric(t, rm, metricEgressTasks)
	assert.Len(t, egressTasks.DataPoints, 2)
	for _, point := range egressTasks.DataPoints {
		taskType, ok := point.Attributes.Value(attribute.Key("task_type"))
		require.True(t, ok)
		switch taskType.AsString() {
		case "relay":
			assert.EqualValues(t, 2, point.Value)
		case "webhook":
			assert.EqualValues(t, 1, point.Value)
		default:
			t.Fatalf("unexpected task type %q", taskType.AsString())
		}
	}

	contextOutcomes := int64SumMetric(t, rm, metricContextOutcomes)
	assert.Len(t, contextOutcomes.DataPoints, 2)
	for _, point := range contextOutcomes.DataPoints {
		terminalAction, ok := point.Attributes.Value(attribute.Key("terminal_action"))
		require.True(t, ok)
		disposition, ok := point.Attributes.Value(attribute.Key("disposition"))
		require.True(t, ok)
		switch terminalAction.AsString() {
		case actionDrop:
			assert.EqualValues(t, 1, point.Value)
			assert.Equal(t, "suppressed", disposition.AsString())
		case actionRelay:
			assert.EqualValues(t, 1, point.Value)
			assert.Equal(t, "delivered", disposition.AsString())
		default:
			t.Fatalf("unexpected terminal action %q", terminalAction.AsString())
		}
	}

	rspamdScans := int64SumMetric(t, rm, metricRspamdScans)
	assert.Len(t, rspamdScans.DataPoints, 2)
	for _, point := range rspamdScans.DataPoints {
		outcome, ok := point.Attributes.Value(attribute.Key("outcome"))
		require.True(t, ok)
		assert.EqualValues(t, 1, point.Value)
		assert.Contains(t, []string{"success", "error"}, outcome.AsString())
	}

	metrics.addActiveSession(ctx, -1)
	rm = collectMetrics(t, reader)
	active = int64SumMetric(t, rm, metricActiveSessions)
	assert.Len(t, active.DataPoints, 1)
	assert.EqualValues(t, 0, active.DataPoints[0].Value)
}

func collectMetrics(t *testing.T, reader *sdkmetric.ManualReader) metricdata.ResourceMetrics {
	t.Helper()

	var rm metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &rm))
	return rm
}

func int64SumMetric(t *testing.T, rm metricdata.ResourceMetrics, name string) metricdata.Sum[int64] {
	t.Helper()

	metric := findMetric(t, rm, name)
	sum, ok := metric.Data.(metricdata.Sum[int64])
	require.Truef(t, ok, "metric %s is not an int64 sum", name)
	return sum
}

func float64HistogramMetric(t *testing.T, rm metricdata.ResourceMetrics, name string) metricdata.Histogram[float64] {
	t.Helper()

	metric := findMetric(t, rm, name)
	histogram, ok := metric.Data.(metricdata.Histogram[float64])
	require.Truef(t, ok, "metric %s is not a float64 histogram", name)
	return histogram
}

func int64HistogramMetric(t *testing.T, rm metricdata.ResourceMetrics, name string) metricdata.Histogram[int64] {
	t.Helper()

	metric := findMetric(t, rm, name)
	histogram, ok := metric.Data.(metricdata.Histogram[int64])
	require.Truef(t, ok, "metric %s is not an int64 histogram", name)
	return histogram
}

func findMetric(t *testing.T, rm metricdata.ResourceMetrics, name string) metricdata.Metrics {
	t.Helper()

	for _, scope := range rm.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name == name {
				return metric
			}
		}
	}
	t.Fatalf("metric %s not found", name)
	return metricdata.Metrics{}
}

func newTestSession(routes inboundRouteResolver) *session {
	return &session{
		logger:    slog.New(slog.DiscardHandler),
		tracer:    otel.Tracer("smtp-mta-test"),
		ctx:       context.Background(),
		sessionID: uuid.New().String(),
		routes:    routes,
		bodyType:  ravenserver.Body7Bit,
	}
}

type slowVerdictScanner struct {
	delay     time.Duration
	scannedAt time.Time
}

func (s *slowVerdictScanner) Scan(context.Context, rawMessageSource, rspamd.ScanRequest) (mailfacts.Verdicts, error) {
	time.Sleep(s.delay)
	s.scannedAt = time.Now()
	return mailfacts.Verdicts{Action: "no action"}, nil
}

type deadlineRecorder struct {
	routingtest.Default
	deadline time.Time
}

func (r *deadlineRecorder) Evaluate(ctx context.Context, listener routingruntime.Listener, input routingruntime.Input) (*mailpolicy.Outcome, error) {
	r.deadline = input.Deadline
	return r.Default.Evaluate(ctx, listener, input)
}

// A slow verdict scan must not spend the routing budget: the budget bounds
// script work only, so a cold scanner cannot fault the script.
func TestResolveRecipientContextsStartsRoutingBudgetAfterScanning(t *testing.T) {
	listenerID := uuid.New()
	tenantID := uuid.New()
	verified := true
	routes := dbmocks.NewMockQuerier(t)
	routes.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID: listenerID, TenantID: tenantID, ListenerType: "mta", RspamdScanningEnabled: true,
	}, nil).Once()
	routes.EXPECT().GetTenantFeature(mock.Anything, db.GetTenantFeatureParams{TenantID: tenantID, Feature: "inbound_spam_scan"}).Return(true, nil).Once()

	scanner := &slowVerdictScanner{delay: 50 * time.Millisecond}
	router := &deadlineRecorder{}
	sess := &session{
		logger:    slog.New(slog.DiscardHandler),
		tracer:    sdktrace.NewTracerProvider().Tracer("smtp-mta-test"),
		ctx:       context.Background(),
		sessionID: uuid.New().String(),
		domain:    "mx.example.test",
		routes:    routes,
		verdicts:  scanner,
		evaluator: router,
		bodyType:  ravenserver.Body7Bit,
		acceptedRecipients: []acceptedRecipient{{
			address: "user@example.test",
			route:   db.InboundRoute{TenantID: tenantID, MtaListenerID: listenerID, DomainName: "example.test", IsVerified: &verified},
		}},
	}

	scans, err := sess.startRecipientScans(context.Background(), fileMessageSource{})
	require.NoError(t, err)
	defer scans.stop()
	_, err = sess.resolveRecipientContexts(context.Background(), scans, messageFacts{})
	require.NoError(t, err)
	require.False(t, scanner.scannedAt.IsZero())
	assert.GreaterOrEqual(t, router.deadline.Sub(scanner.scannedAt), mailpolicy.TransactionBudget-time.Millisecond,
		"the routing budget started before verdict scanning finished")
}

// recordingSPFVerifier implements spfVerifier. Each SPF check reports its
// context and then holds until release is closed (or the check is cancelled).
type recordingSPFVerifier struct {
	started    chan context.Context
	release    chan struct{}
	spfChecks  atomic.Int32
	verifySPFs []*spfOutcome
}

func (v *recordingSPFVerifier) VerifySPF(ctx context.Context, _ authenticationVerifierInput) spfOutcome {
	v.spfChecks.Add(1)
	v.started <- ctx
	select {
	case <-v.release:
		return spfOutcome{received: spf.Received{Result: spf.StatusPass}, domain: "example.net"}
	case <-ctx.Done():
		return spfOutcome{received: spf.Received{Result: spf.StatusTemperror}, err: ctx.Err()}
	}
}

func (v *recordingSPFVerifier) Verify(_ context.Context, input authenticationVerifierInput, _ mail.Headers, _ rawMessageSource) mailfacts.Auth {
	v.verifySPFs = append(v.verifySPFs, input.SPF)
	if input.SPF == nil {
		return mailfacts.Auth{}
	}
	return mailfacts.Auth{SPF: mailfacts.SPF{Status: string(input.SPF.received.Result)}}
}

func acceptRouteForSPFTest(t *testing.T) *dbmocks.MockQuerier {
	t.Helper()
	queries := dbmocks.NewMockQuerier(t)
	verified := true
	route := db.InboundRoute{TenantID: uuid.New(), MtaListenerID: uuid.New(), DomainName: "example.test", IsVerified: &verified}
	queries.EXPECT().GetInboundRouteByDomain(mock.Anything, "example.test").Return(route, nil).Maybe()
	queries.EXPECT().GetInboundRouteByDomain(mock.Anything, "missing.test").Return(db.InboundRoute{}, pgx.ErrNoRows).Maybe()
	return queries
}

// SPF needs only the client, HELO, and envelope sender, so it starts at the
// first routed recipient and DATA reuses the result instead of resolving it
// again after the body arrives.
func TestSessionStartsSPFAtFirstRoutedRecipientAndReusesItInData(t *testing.T) {
	queries := acceptRouteForSPFTest(t)
	verifier := &recordingSPFVerifier{started: make(chan context.Context, 1), release: make(chan struct{})}
	sess := newTestSession(queries)
	sess.auth = verifier
	sess.mailFrom = "sender@example.net"

	require.NoError(t, sess.Rcpt("a@example.test", nil))
	select {
	case <-verifier.started:
	case <-time.After(5 * time.Second):
		t.Fatal("SPF must start once a recipient is routed, before DATA")
	}
	require.NoError(t, sess.Rcpt("b@example.test", nil))
	close(verifier.release)

	outcome := sess.prefetchedSPF(context.Background(), sess.authenticationInput())
	require.NotNil(t, outcome)
	assert.Equal(t, spf.StatusPass, outcome.received.Result)
	assert.Equal(t, int32(1), verifier.spfChecks.Load(), "one SPF check per transaction")
}

func TestSessionResetCancelsSPFCheck(t *testing.T) {
	queries := acceptRouteForSPFTest(t)
	verifier := &recordingSPFVerifier{started: make(chan context.Context, 1), release: make(chan struct{})}
	sess := newTestSession(queries)
	sess.auth = verifier
	sess.mailFrom = "sender@example.net"

	require.NoError(t, sess.Rcpt("a@example.test", nil))
	var checkCtx context.Context
	select {
	case checkCtx = <-verifier.started:
	case <-time.After(5 * time.Second):
		t.Fatal("SPF check did not start")
	}
	sess.Reset()
	select {
	case <-checkCtx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("RSET must cancel the transaction's SPF check")
	}
	assert.Nil(t, sess.spf)
}

// A refused recipient never starts SPF, so a dictionary attack or mail for an
// unserved domain costs no SPF lookups.
func TestSessionRefusedRecipientsDoNotStartSPF(t *testing.T) {
	queries := acceptRouteForSPFTest(t)
	verifier := &recordingSPFVerifier{started: make(chan context.Context, 1), release: make(chan struct{})}
	sess := newTestSession(queries)
	sess.auth = verifier
	sess.mailFrom = "sender@example.net"

	require.Error(t, sess.Rcpt("user@missing.test", nil))
	assert.Nil(t, sess.spf)
	assert.Equal(t, int32(0), verifier.spfChecks.Load())
}

// A changed transaction input (for example a different sender) is never
// served a stale prefetched SPF result.
func TestPrefetchedSPFIgnoresAResultForDifferentInput(t *testing.T) {
	queries := acceptRouteForSPFTest(t)
	verifier := &recordingSPFVerifier{started: make(chan context.Context, 1), release: make(chan struct{})}
	close(verifier.release)
	sess := newTestSession(queries)
	sess.auth = verifier
	sess.mailFrom = "sender@example.net"
	require.NoError(t, sess.Rcpt("a@example.test", nil))
	<-verifier.started

	changed := sess.authenticationInput()
	changed.MailFrom = "other@example.net"
	assert.Nil(t, sess.prefetchedSPF(context.Background(), changed))
	sess.stopSPFPrefetch()
}

// MTA routing facts expose the message recipients routed to the current listener and workspace,
// never a recipient routed to another listener or workspace in the same transaction.
func TestRecipientFactsScopeRecipientsToListenerAndWorkspace(t *testing.T) {
	sess := newTestSession(dbmocks.NewMockQuerier(t))
	sess.evaluator = routingtest.Default{}
	tenantA, tenantB := uuid.New(), uuid.New()
	listenerID, otherListenerID := uuid.New(), uuid.New()
	sess.acceptedRecipients = []acceptedRecipient{
		{address: "a@example.test", route: db.InboundRoute{TenantID: tenantA, MtaListenerID: listenerID}},
		{address: "b@example.test", route: db.InboundRoute{TenantID: tenantA, MtaListenerID: listenerID}},
		{address: "c@example.test", route: db.InboundRoute{TenantID: tenantA, MtaListenerID: otherListenerID}},
		{address: "d@example.test", route: db.InboundRoute{TenantID: tenantB, MtaListenerID: listenerID}},
	}
	listener := db.Listener{ID: listenerID, TenantID: tenantA, ListenerType: mailfacts.ListenerMTA}
	facts, err := sess.recipientFacts(context.Background(), sess.acceptedRecipients[0], listener, mailfacts.Verdicts{}, messageFacts{ref: "ref"})
	require.NoError(t, err)
	assert.Equal(t, []string{"a@example.test", "b@example.test"}, facts.RcptTo)
	assert.Equal(t, "a@example.test", facts.Rcpt)

	envelope, ok := facts.Lookup("envelope")
	require.True(t, ok)
	assert.Equal(t, []any{"a@example.test", "b@example.test"}, envelope.(map[string]any)["rcpt_to"])
	message, ok := facts.Lookup("message")
	require.True(t, ok)
	assert.Equal(t, 2, message.(map[string]any)["recipient_count"])
}

// Every recipient context with body access shares the message's one Content,
// so a multi-recipient message is parsed at most once.
func TestRecipientFactsShareOneContentPerMessage(t *testing.T) {
	sess := newTestSession(dbmocks.NewMockQuerier(t))
	sess.evaluator = routingtest.Default{}
	content := mailfacts.ContentFromParts("hello", "", nil)
	message := messageFacts{ref: "ref", content: content}
	listener := db.Listener{ID: uuid.New(), ListenerType: "mta", ScriptBodyAccess: true}
	for _, address := range []string{"a@example.test", "b@example.test"} {
		facts, err := sess.recipientFacts(context.Background(), acceptedRecipient{address: address, route: db.InboundRoute{TenantID: uuid.New()}},
			listener, mailfacts.Verdicts{}, message)
		require.NoError(t, err)
		assert.Same(t, content, facts.Content)
	}
	withoutAccess, err := sess.recipientFacts(context.Background(), acceptedRecipient{address: "c@example.test"},
		db.Listener{ID: uuid.New(), ListenerType: "mta"}, mailfacts.Verdicts{}, message)
	require.NoError(t, err)
	assert.Nil(t, withoutAccess.Content)
}
