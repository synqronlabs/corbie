package submission

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"

	"github.com/synqronlabs/raven/mail"
	"github.com/synqronlabs/raven/sasl"
	ravenserver "github.com/synqronlabs/raven/server"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	tracetest "go.opentelemetry.io/otel/sdk/trace/tracetest"

	"corbie.sh/credentials"
	"corbie.sh/routing/runtime/routingtest"
	db "corbie.sh/store/postgres/gen"
	dbmocks "corbie.sh/store/postgres/gen/mocks"
)

func TestSubmissionRecipientLimitIncludesBcc(t *testing.T) {
	recipients := make([]string, maxSubmissionRecipients-1)
	for index := range recipients {
		recipients[index] = fmt.Sprintf("recipient-%d@example.test", index)
	}
	headers := mail.Headers{{Name: bccHeader, Value: "audit@example.test, archive@example.test"}}

	expanded, _, err := stripBccHeaders(&headers, recipients)
	require.NoError(t, err)
	assert.ErrorIs(t, validateSubmissionRecipientCount(expanded), errSubmissionRecipientLimit)
}

func TestTooManySubmissionRecipientsUsesPermanentDataResponse(t *testing.T) {
	rejection := tooManySubmissionRecipientsRejection(1024, errSubmissionRecipientLimit)

	require.NotNil(t, rejection.smtpError)
	assert.Equal(t, 552, rejection.smtpError.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 5, 3}, rejection.smtpError.EnhancedCode)
	assert.Equal(t, "too many recipients", rejection.smtpError.Message)
}

func TestResolveSubmissionTerminalActionDrop(t *testing.T) {
	result, err := resolveTerminalAction(routingDecision{
		TerminalAction:        actionDrop,
		TerminalActionPayload: []byte(`{"audit_reason":"compromised account suspected"}`),
	})
	require.NoError(t, err)
	assert.Equal(t, "dropped", result.disposition)
	assert.Equal(t, "compromised account suspected", result.auditReason)
	assert.Nil(t, result.smtpError)
}

func TestResolveSubmissionTerminalActionReject(t *testing.T) {
	result, err := resolveTerminalAction(routingDecision{
		TerminalAction:        actionReject,
		TerminalActionPayload: []byte(`{"smtp_status_code":554,"enhanced_status_code":"5.7.23","message":"tenant policy violation","audit_reason":"malware signal"}`),
	})
	require.NoError(t, err)
	require.NotNil(t, result.smtpError)
	assert.Equal(t, "rejected", result.disposition)
	assert.Equal(t, "malware signal", result.auditReason)
	assert.Equal(t, 554, result.smtpError.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 7, 23}, result.smtpError.EnhancedCode)
	assert.Equal(t, "tenant policy violation", result.smtpError.Message)
}

func TestResolveSubmissionTerminalActionRejectUsesDefaults(t *testing.T) {
	result, err := resolveTerminalAction(routingDecision{
		TerminalAction: actionReject,
	})
	require.NoError(t, err)
	require.NotNil(t, result.smtpError)
	assert.Equal(t, defaultRejectSMTPStatusCode, result.smtpError.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 7, 1}, result.smtpError.EnhancedCode)
	assert.Equal(t, defaultRejectMessage, result.smtpError.Message)
}

func TestSessionResolveRoutingDecisionUsesProvidedParentContext(t *testing.T) {
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	defer func() {
		require.NoError(t, provider.Shutdown(context.Background()))
	}()

	listenerID := uuid.New()
	queries := &dbmocks.MockQuerier{}

	sess := &session{
		ctx:       context.Background(),
		tracer:    provider.Tracer("smtp-submission-test"),
		listener:  db.Listener{ID: listenerID, ListenerType: listenerType},
		to:        []string{"recipient@example.test"},
		rules:     queries,
		evaluator: routingtest.Default{},
	}

	parentCtx, parentSpan := sess.startSpan("smtp.submission.data")
	_, err := sess.resolveRoutingDecision(parentCtx, mail.Headers{{Name: "Subject", Value: "Launch"}}, "ref-1", 64)
	parentSpan.End()
	require.NoError(t, err)

	spans := exporter.GetSpans()
	require.Len(t, spans, 2)
	spanByName := make(map[string]tracetest.SpanStub, len(spans))
	for _, span := range spans {
		spanByName[span.Name] = span
	}

	dataSpan, ok := spanByName["smtp.submission.data"]
	require.True(t, ok)
	routingSpan, ok := spanByName["smtp.submission.resolve_routing"]
	require.True(t, ok)
	assert.Equal(t, dataSpan.SpanContext.SpanID(), routingSpan.Parent.SpanID())
	queries.AssertExpectations(t)
}

func TestSessionResetClearsTransactionState(t *testing.T) {
	session := &session{
		bodyType:     ravenserver.BodyBinaryMIME,
		requiresUTF8: true,
		requireTLS:   true,
		deliveryBy:   &ravenserver.DeliveryBy{Seconds: 600, Mode: ravenserver.DeliveryByModeReturn, Trace: true},
		from:         "sender@example.test",
		to:           []string{"recipient@example.test"},
	}

	session.Reset()

	assert.Equal(t, ravenserver.Body7Bit, session.bodyType)
	assert.False(t, session.requiresUTF8)
	assert.False(t, session.requireTLS)
	assert.Nil(t, session.deliveryBy)
	assert.Empty(t, session.from)
	assert.Nil(t, session.to)
}

func TestSessionMailTracksRequireTLS(t *testing.T) {
	tenantID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()

	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	_, span := sdktrace.NewTracerProvider().Tracer("smtp-submission-test").Start(context.Background(), "session")

	session := &session{
		ctx:      context.Background(),
		span:     span,
		conn:     conn,
		tenantID: tenantID,
		listener: db.Listener{ID: uuid.New(), TenantID: tenantID, ListenerType: listenerType},
		rules:    queries,
		bodyType: ravenserver.BodyBinaryMIME,
	}

	err := session.Mail("sender@example.test", &ravenserver.MailOptions{
		Body:       ravenserver.Body8BitMIME,
		UTF8:       true,
		RequireTLS: true,
		DeliveryBy: &ravenserver.DeliveryBy{Seconds: 600, Mode: ravenserver.DeliveryByModeReturn, Trace: true},
	})
	require.NoError(t, err)
	assert.Equal(t, ravenserver.Body8BitMIME, session.bodyType)
	assert.True(t, session.requiresUTF8)
	assert.True(t, session.requireTLS)
	require.NotNil(t, session.deliveryBy)
	assert.EqualValues(t, 600, session.deliveryBy.Seconds)
	assert.Equal(t, ravenserver.DeliveryByModeReturn, session.deliveryBy.Mode)
	assert.True(t, session.deliveryBy.Trace)
	assert.Equal(t, "sender@example.test", session.from)
	assert.Nil(t, session.to)
	queries.AssertExpectations(t)
}

func TestBackendConnectionStateRemovedWhenConnectionContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	conn := &ravenserver.Conn{}
	setSubmissionTestConnField(t, conn, "ctx", ctx)
	b := &backend{connections: make(map[*ravenserver.Conn]*connectionAuthState)}

	b.connectionState(conn)
	b.connectionsMu.Lock()
	assert.Len(t, b.connections, 1)
	b.connectionsMu.Unlock()

	cancel()
	require.Eventually(t, func() bool {
		b.connectionsMu.Lock()
		defer b.connectionsMu.Unlock()
		return len(b.connections) == 0
	}, time.Second, time.Millisecond)
}

func TestSessionDoesNotTrustAuthenticatedWithoutMatchingConnectionBinding(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	_, span := sdktrace.NewTracerProvider().Tracer("smtp-submission-test").Start(context.Background(), "session")
	state := &connectionAuthState{}
	otherTenantID := uuid.New()
	state.store(authResult{
		tenantID: otherTenantID,
		listener: db.Listener{ID: uuid.New(), TenantID: otherTenantID, ListenerType: listenerType},
	})
	session := &session{
		ctx:             context.Background(),
		span:            span,
		conn:            conn,
		connectionState: state,
		tenantID:        tenantID,
		listener:        db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType},
	}

	err := session.checkAuth(context.Background(), "MAIL")

	require.ErrorIs(t, err, ravenserver.ErrAuthRequired)
}

func TestSessionMailRejectsSuspendedTenant(t *testing.T) {
	tenantID := uuid.New()
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	_, span := sdktrace.NewTracerProvider().Tracer("smtp-submission-test").Start(context.Background(), "session")

	session := &session{
		ctx:         context.Background(),
		span:        span,
		conn:        conn,
		tenantID:    tenantID,
		listener:    db.Listener{ID: uuid.New(), TenantID: tenantID, ListenerType: listenerType},
		tenantState: staticTenantSuspensionStore{suspended: true},
	}

	err := session.Mail("sender@example.test", nil)
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 550, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{5, 7, 1}, smtpErr.EnhancedCode)
	assert.Equal(t, "tenant suspended", smtpErr.Message)
}

func TestSessionMailDefersWhenTenantSuspensionCheckFails(t *testing.T) {
	tenantID := uuid.New()
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	_, span := sdktrace.NewTracerProvider().Tracer("smtp-submission-test").Start(context.Background(), "session")

	session := &session{
		ctx:         context.Background(),
		span:        span,
		conn:        conn,
		tenantID:    tenantID,
		listener:    db.Listener{ID: uuid.New(), TenantID: tenantID, ListenerType: listenerType},
		tenantState: staticTenantSuspensionStore{err: errors.New("database unavailable")},
	}

	err := session.Mail("sender@example.test", nil)
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, "unable to verify tenant state", smtpErr.Message)
}

func TestSessionMailDefersWhenAbusePauseCheckFails(t *testing.T) {
	tenantID := uuid.New()
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	_, span := sdktrace.NewTracerProvider().Tracer("smtp-submission-test").Start(context.Background(), "session")

	session := &session{
		ctx: context.Background(), span: span, conn: conn, tenantID: tenantID,
		listener:      db.Listener{ID: uuid.New(), TenantID: tenantID, ListenerType: listenerType},
		abuseControls: staticAbuseControlStore{err: errors.New("database unavailable")}, stateChecksRequired: true,
	}
	err := session.Mail("sender@example.test", nil)
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, "unable to verify outbound sending state", smtpErr.Message)
}

// An outbound hold defers with 451 4.7.1, so a client does not bounce its queue over a short hold
// (core/docs/design/delivery.md).
func TestSessionMailDefersWhileOutboundHeld(t *testing.T) {
	tenantID := uuid.New()
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	_, span := sdktrace.NewTracerProvider().Tracer("smtp-submission-test").Start(context.Background(), "session")

	session := &session{
		ctx: context.Background(), span: span, conn: conn, tenantID: tenantID,
		listener:      db.Listener{ID: uuid.New(), TenantID: tenantID, ListenerType: listenerType},
		abuseControls: staticAbuseControlStore{paused: true}, stateChecksRequired: true,
	}
	err := session.Mail("sender@example.test", nil)
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, ravenserver.EnhancedCode{4, 7, 1}, smtpErr.EnhancedCode)
	assert.Equal(t, "outbound sending paused", smtpErr.Message)
}

func TestSessionMailDefersWhenSendingDomainPolicyLookupFails(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	domainID := uuid.New()
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		ID:             domainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().ListSubmissionListenerDomainGrants(mock.Anything, listenerID).Return(nil, errors.New("database unavailable")).Once()
	conn, cleanupConn := newAuthenticatedSubmissionTestConn(t)
	defer cleanupConn()
	_, span := sdktrace.NewTracerProvider().Tracer("smtp-submission-test").Start(context.Background(), "session")

	session := &session{
		ctx:      context.Background(),
		span:     span,
		conn:     conn,
		tenantID: tenantID,
		listener: db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType},
		rules:    queries,
	}

	err := session.Mail("sender@example.test", nil)
	require.Error(t, err)
	var smtpErr *ravenserver.SMTPError
	require.ErrorAs(t, err, &smtpErr)
	assert.Equal(t, 451, smtpErr.Code)
	assert.Equal(t, "unable to verify MAIL FROM domain authorization", smtpErr.Message)
	queries.AssertExpectations(t)
}

func TestSessionResolveVerifiedSendingDomainAllowsVerifiedParentDomain(t *testing.T) {
	tenantID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "bounces.example.test",
	}).Return(db.Domain{}, pgx.ErrNoRows).Once()
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()

	session := &session{
		tenantID: tenantID,
		rules:    queries,
	}

	verifiedDomain, err := session.resolveVerifiedSendingDomain(context.Background(), "bounces.example.test")
	require.NoError(t, err)
	assert.Equal(t, "example.test", verifiedDomain.DomainName)
	queries.AssertExpectations(t)
}

func TestSessionResolveVerifiedSendingDomainRequiresExactListenerGrant(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	domainID := uuid.New()
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		ID:             domainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().ListSubmissionListenerDomainGrants(mock.Anything, listenerID).Return([]db.ListSubmissionListenerDomainGrantsRow{{
		TenantID:       tenantID,
		ListenerID:     listenerID,
		DomainID:       domainID,
		SubdomainScope: subdomainScopeExact,
	}}, nil).Once()

	session := &session{
		tenantID: tenantID,
		listener: db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType},
		rules:    queries,
	}

	resolved, err := session.resolveVerifiedSendingDomain(context.Background(), "example.test")
	require.NoError(t, err)
	assert.Equal(t, domainID, resolved.ID)
	queries.AssertExpectations(t)
}

func TestSessionResolveVerifiedSendingDomainRejectsSubdomainForExactGrant(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	domainID := uuid.New()
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "news.example.test",
	}).Return(db.Domain{}, pgx.ErrNoRows).Once()
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		ID:             domainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().ListSubmissionListenerDomainGrants(mock.Anything, listenerID).Return([]db.ListSubmissionListenerDomainGrantsRow{{
		TenantID:       tenantID,
		ListenerID:     listenerID,
		DomainID:       domainID,
		SubdomainScope: subdomainScopeExact,
	}}, nil).Once()

	session := &session{
		tenantID: tenantID,
		listener: db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType},
		rules:    queries,
	}

	_, err := session.resolveVerifiedSendingDomain(context.Background(), "news.example.test")
	require.ErrorIs(t, err, errSendingDomainNotGranted)
	queries.AssertExpectations(t)
}

func TestSessionResolveVerifiedSendingDomainRejectsGrantFromAnotherListener(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	domainID := uuid.New()
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetDomainByName(mock.Anything, mock.Anything).Return(db.Domain{
		ID:             domainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().ListSubmissionListenerDomainGrants(mock.Anything, listenerID).Return([]db.ListSubmissionListenerDomainGrantsRow{{
		TenantID:       tenantID,
		ListenerID:     uuid.New(),
		DomainID:       domainID,
		SubdomainScope: subdomainScopeIncludeSubdomains,
	}}, nil).Once()

	session := &session{
		tenantID: tenantID,
		listener: db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType},
		rules:    queries,
	}

	_, err := session.resolveVerifiedSendingDomain(context.Background(), "example.test")
	require.ErrorIs(t, err, errSendingDomainNotGranted)
	queries.AssertExpectations(t)
}

func TestSessionResolveVerifiedSendingDomainAllowsSubdomainGrant(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	domainID := uuid.New()
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "news.example.test",
	}).Return(db.Domain{}, pgx.ErrNoRows).Once()
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		ID:             domainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().ListSubmissionListenerDomainGrants(mock.Anything, listenerID).Return([]db.ListSubmissionListenerDomainGrantsRow{{
		TenantID:       tenantID,
		ListenerID:     listenerID,
		DomainID:       domainID,
		SubdomainScope: subdomainScopeIncludeSubdomains,
	}}, nil).Once()

	session := &session{
		tenantID: tenantID,
		listener: db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType},
		rules:    queries,
	}

	resolved, err := session.resolveVerifiedSendingDomain(context.Background(), "news.example.test")
	require.NoError(t, err)
	assert.Equal(t, domainID, resolved.ID)
	queries.AssertExpectations(t)
}

func TestSessionResolveVerifiedSendingDomainDefersPolicyLookupFailure(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	domainID := uuid.New()
	queries := dbmocks.NewMockQuerier(t)
	queries.EXPECT().GetDomainByName(mock.Anything, mock.Anything).Return(db.Domain{
		ID:             domainID,
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().ListSubmissionListenerDomainGrants(mock.Anything, listenerID).Return(nil, errors.New("database unavailable")).Once()

	session := &session{
		tenantID: tenantID,
		listener: db.Listener{ID: listenerID, TenantID: tenantID, ListenerType: listenerType},
		rules:    queries,
	}

	_, err := session.resolveVerifiedSendingDomain(context.Background(), "example.test")
	require.ErrorIs(t, err, errSendingDomainLookup)
	queries.AssertExpectations(t)
}

func TestSessionResolveVerifiedSendingDomainRejectsUnverifiedOwnedDomain(t *testing.T) {
	tenantID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new("pending"),
		SendingEnabled: true,
	}, nil).Once()

	session := &session{
		tenantID: tenantID,
		rules:    queries,
	}

	_, err := session.resolveVerifiedSendingDomain(context.Background(), "example.test")
	require.Error(t, err)
	require.ErrorContains(t, err, `tenant sending domain "example.test" is not verified`)
	queries.AssertExpectations(t)
}

func TestSessionResolveVerifiedSendingDomainRejectsInboundOnlyDomain(t *testing.T) {
	tenantID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID: tenantID, DomainName: "example.test",
	}).Return(db.Domain{
		TenantID: tenantID, DomainName: "example.test", Status: new(verifiedSendingDomainStatus),
	}, nil).Once()

	session := &session{tenantID: tenantID, rules: queries}

	_, err := session.resolveVerifiedSendingDomain(context.Background(), "example.test")
	require.ErrorIs(t, err, errSendingDomainDisabled)
	assert.Equal(t, "sending_not_enabled", sendingDomainRejectionReason(err))
}

func TestSessionValidateFromHeaderDomainsAllowsVerifiedParentDomain(t *testing.T) {
	tenantID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "news.example.test",
	}).Return(db.Domain{}, pgx.ErrNoRows).Once()
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()

	session := &session{
		tenantID: tenantID,
		rules:    queries,
	}

	verifiedDomains, err := session.validateFromHeaderDomains(context.Background(), `Marketing <sender@news.example.test>`)
	require.NoError(t, err)
	require.Len(t, verifiedDomains, 1)
	assert.Equal(t, "example.test", verifiedDomains[0].DomainName)
	queries.AssertExpectations(t)
}

func TestSessionValidateFromHeaderDomainsRejectsUnknownTenantDomain(t *testing.T) {
	tenantID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "outside.test",
	}).Return(db.Domain{}, pgx.ErrNoRows).Once()

	session := &session{
		tenantID: tenantID,
		rules:    queries,
	}

	_, err := session.validateFromHeaderDomains(context.Background(), `Intruder <sender@outside.test>`)
	require.Error(t, err)
	require.ErrorContains(t, err, `validate From header mailbox "sender@outside.test"`)
	require.ErrorContains(t, err, `tenant does not own a verified sending domain for "outside.test"`)
	queries.AssertExpectations(t)
}

func TestSessionValidateFromHeaderDomainsResolvesMultipleMailboxes(t *testing.T) {
	tenantID := uuid.New()
	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "news.example.test",
	}).Return(db.Domain{}, pgx.ErrNoRows).Once()
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "example.test",
	}).Return(db.Domain{
		TenantID:       tenantID,
		DomainName:     "example.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()
	queries.EXPECT().GetDomainByName(mock.Anything, db.GetDomainByNameParams{
		TenantID:   tenantID,
		DomainName: "other.test",
	}).Return(db.Domain{
		TenantID:       tenantID,
		DomainName:     "other.test",
		Status:         new(verifiedSendingDomainStatus),
		SendingEnabled: true,
	}, nil).Once()

	session := &session{
		tenantID: tenantID,
		rules:    queries,
	}

	verifiedDomains, err := session.validateFromHeaderDomains(
		context.Background(),
		`Marketing <sender@news.example.test>, Support <support@other.test>`,
	)
	require.NoError(t, err)
	require.Len(t, verifiedDomains, 2)
	assert.Equal(t, "example.test", verifiedDomains[0].DomainName)
	assert.Equal(t, "other.test", verifiedDomains[1].DomainName)
	queries.AssertExpectations(t)
}

func TestEnsureSubmissionMessageIDHeadersSingleRecipientPreservesExistingMessageID(t *testing.T) {
	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: messageIDHeader, Value: "<existing@example.test>"},
		{Name: submissionMessageIDHdr, Value: "<client-supplied@example.test>"},
	}

	generatedMessageID, err := ensureMessageIDHeaders(&headers, "submit.example.test")
	require.NoError(t, err)
	require.NoError(t, headers.Validate())
	assert.Equal(t, "<existing@example.test>", generatedMessageID)
	assert.Equal(t, generatedMessageID, headers.Get(submissionMessageIDHdr))
	assert.Equal(t, "<existing@example.test>", headers.Get(messageIDHeader))
	assert.Equal(t, 1, headers.Count(submissionMessageIDHdr))
	assert.Equal(t, 1, headers.Count(messageIDHeader))
	assert.Equal(t, "<existing@example.test>", headers.Get(originalMessageIDHdr))
	assert.Equal(t, 1, headers.Count(originalMessageIDHdr))
}

func TestEnsureSubmissionMessageIDHeadersSingleRecipientBackfillsMessageIDWhenMissing(t *testing.T) {
	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: submissionMessageIDHdr, Value: "<client-supplied@example.test>"},
	}

	generatedMessageID, err := ensureMessageIDHeaders(&headers, "submit.example.test")
	require.NoError(t, err)
	require.NoError(t, headers.Validate())
	assertSubmissionMessageID(t, generatedMessageID)
	assert.Equal(t, generatedMessageID, headers.Get(submissionMessageIDHdr))
	assert.Equal(t, generatedMessageID, headers.Get(messageIDHeader))
	assert.Equal(t, 1, headers.Count(submissionMessageIDHdr))
	assert.Equal(t, 1, headers.Count(messageIDHeader))
}

func TestPrepareSubmissionHeadersMultipleRecipientsGeneratesSharedSubmissionIDAndPerTaskMessageIDs(t *testing.T) {
	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "first@example.test, second@example.test"},
		{Name: messageIDHeader, Value: "<existing@example.test>"},
		{Name: submissionMessageIDHdr, Value: "<client-supplied@example.test>"},
	}

	plan, err := prepareHeaders(&headers, "submit.example.test", 2)
	require.NoError(t, err)
	assertSubmissionMessageID(t, plan.submissionMessageID)
	assert.Empty(t, plan.finalMessageID)
	assert.Equal(t, "<existing@example.test>", plan.originalMessageID)
	assert.True(t, plan.multipleRecipients)

	baseHeaders := mail.ParseHeaders(plan.headerBlock)
	require.NoError(t, baseHeaders.Validate())
	assert.Equal(t, plan.submissionMessageID, baseHeaders.Get(submissionMessageIDHdr))
	assert.Equal(t, "<existing@example.test>", baseHeaders.Get(originalMessageIDHdr))
	assert.Zero(t, baseHeaders.Count(messageIDHeader))

	firstHeaderBlock, firstMessageID, err := plan.buildTaskHeaderBlock("submit.example.test")
	require.NoError(t, err)
	secondHeaderBlock, secondMessageID, err := plan.buildTaskHeaderBlock("submit.example.test")
	require.NoError(t, err)
	assert.NotEqual(t, firstMessageID, secondMessageID)
	assertSubmissionMessageID(t, firstMessageID)
	assertSubmissionMessageID(t, secondMessageID)

	firstHeaders := mail.ParseHeaders(firstHeaderBlock)
	secondHeaders := mail.ParseHeaders(secondHeaderBlock)
	require.NoError(t, firstHeaders.Validate())
	require.NoError(t, secondHeaders.Validate())
	assert.Equal(t, plan.submissionMessageID, firstHeaders.Get(submissionMessageIDHdr))
	assert.Equal(t, plan.submissionMessageID, secondHeaders.Get(submissionMessageIDHdr))
	assert.Equal(t, "<existing@example.test>", firstHeaders.Get(originalMessageIDHdr))
	assert.Equal(t, "<existing@example.test>", secondHeaders.Get(originalMessageIDHdr))
	assert.Equal(t, firstMessageID, firstHeaders.Get(messageIDHeader))
	assert.Equal(t, secondMessageID, secondHeaders.Get(messageIDHeader))
	assert.Equal(t, 1, firstHeaders.Count(messageIDHeader))
	assert.Equal(t, 1, secondHeaders.Count(messageIDHeader))
}

func TestStripSubmissionReservedHeadersKeepsOnlyPrependedReceived(t *testing.T) {
	strippedHeaderNames := []string{
		"DKIM-Signature",
		"Authentication-Results",
		"ARC-Seal",
		"ARC-Message-Signature",
		"ARC-Authentication-Results",
		"Received-SPF",
		"VBR-Info",
		"Return-Path",
		"Delivered-To",
		"Envelope-To",
		"X-Envelope-To",
		"X-Spam-Status",
		"X-Spam-Flag",
		"X-Spam-Level",
		"X-Spam-Score",
		"X-Virus-Status",
		"X-Virus-Scanned",
	}
	ravenReceived := "from client.example.test (192.0.2.10)\r\n\tby submit.example.test with ESMTPS id abc123\r\n\t; Fri, 24 Apr 2026 12:00:00 +0000"
	headers := mail.Headers{
		{Name: "Received", Value: ravenReceived},
		{Name: "Received", Value: "from hop1.example.test by hop2.example.test; Fri, 24 Apr 2026 11:59:00 +0000"},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "recipient@example.test"},
		{Name: "Subject", Value: "Launch"},
	}
	for _, headerName := range strippedHeaderNames {
		headers = append(headers, mail.Header{Name: headerName, Value: "placeholder"})
	}
	headers = append(headers, mail.Header{Name: submissionMessageIDHdr, Value: "<client-supplied@example.test>"})

	generatedMessageID, err := ensureMessageIDHeaders(&headers, "submit.example.test")
	require.NoError(t, err)

	stripReservedHeaders(&headers)

	assertSubmissionMessageID(t, generatedMessageID)
	assert.Equal(t, 1, headers.Count("Received"))
	assert.Equal(t, ravenReceived, headers.Get("Received"))
	assert.Equal(t, "Launch", headers.Get("Subject"))
	assert.Equal(t, generatedMessageID, headers.Get(submissionMessageIDHdr))
	assert.Equal(t, generatedMessageID, headers.Get(messageIDHeader))
	for _, headerName := range strippedHeaderNames {
		assert.Zero(t, headers.Count(headerName), headerName)
	}
}

func TestStripBccHeadersAndAddEnvelopeRecipients(t *testing.T) {
	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: "To", Value: "visible@example.test"},
		{Name: bccHeader, Value: `Blind One <blind1@example.test>, blind2@example.test`},
	}
	require.NoError(t, headers.Validate())

	updatedRecipients, bccRecipientCount, err := stripBccHeaders(&headers, []string{"visible@example.test"})
	require.NoError(t, err)
	require.NoError(t, headers.Validate())
	assert.Equal(t, []string{"visible@example.test", "blind1@example.test", "blind2@example.test"}, updatedRecipients)
	assert.Equal(t, 2, bccRecipientCount)
	assert.Zero(t, headers.Count(bccHeader))
	assert.Empty(t, headers.Get(bccHeader))
}

func TestStripBccHeadersAndAddEnvelopeRecipientsAllowsEmptyBcc(t *testing.T) {
	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: bccHeader, Value: " (hidden recipients) "},
	}
	require.NoError(t, headers.Validate())

	updatedRecipients, bccRecipientCount, err := stripBccHeaders(&headers, []string{"visible@example.test"})
	require.NoError(t, err)
	require.NoError(t, headers.Validate())
	assert.Equal(t, []string{"visible@example.test"}, updatedRecipients)
	assert.Equal(t, 0, bccRecipientCount)
	assert.Equal(t, 1, headers.Count(bccHeader))
	assert.Empty(t, headers.Get(bccHeader))
}

func TestStripBccHeadersAndAddEnvelopeRecipientsRetainsEmptyBccForBlindOnly(t *testing.T) {
	headers := mail.Headers{
		{Name: "Date", Value: time.Now().UTC().Format(time.RFC1123Z)},
		{Name: "From", Value: "sender@example.test"},
		{Name: bccHeader, Value: `Blind One <blind1@example.test>`},
	}
	require.NoError(t, headers.Validate())

	updatedRecipients, bccRecipientCount, err := stripBccHeaders(&headers, nil)
	require.NoError(t, err)
	require.NoError(t, headers.Validate())
	assert.Equal(t, []string{"blind1@example.test"}, updatedRecipients)
	assert.Equal(t, 1, bccRecipientCount)
	assert.Equal(t, 1, headers.Count(bccHeader))
	assert.Empty(t, headers.Get(bccHeader))
	assert.Zero(t, headers.Count("To"))
	assert.Zero(t, headers.Count("Cc"))
}

func TestAuthVerifierVerifyResolvesSubmissionListener(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	passwordHash, err := credentials.Hash("dev-secret")
	require.NoError(t, err)

	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().ListListenerCredentialsByUsername(mock.Anything, "crb_tx_demo").Return([]db.ListenerCredential{{
		TenantID:   tenantID,
		ListenerID: listenerID,
		Username:   "crb_tx_demo",
		SecretHash: passwordHash,
	}}, nil).Once()
	queries.EXPECT().GetListener(mock.Anything, listenerID).Return(db.Listener{
		ID:           listenerID,
		TenantID:     tenantID,
		ListenerType: listenerType,
		StreamType:   "transactional",
	}, nil).Once()

	resolved, err := newAuthVerifier(queries).Verify(context.Background(), &sasl.Credentials{
		AuthenticationID: "crb_tx_demo",
		Password:         "dev-secret",
	})
	require.NoError(t, err)
	assert.Equal(t, tenantID, resolved.tenantID)
	assert.Equal(t, listenerID, resolved.listener.ID)
	assert.Equal(t, listenerType, resolved.listener.ListenerType)
	queries.AssertExpectations(t)
}

func TestAuthVerifierRejectsAmbiguousCredentials(t *testing.T) {
	tenantID := uuid.New()
	passwordHash, err := credentials.Hash("dev-secret")
	require.NoError(t, err)

	queries := &dbmocks.MockQuerier{}
	queries.EXPECT().ListListenerCredentialsByUsername(mock.Anything, "crb_tx_demo").Return([]db.ListenerCredential{
		{
			TenantID:   tenantID,
			ListenerID: uuid.New(),
			Username:   "crb_tx_demo",
			SecretHash: passwordHash,
		},
		{
			TenantID:   tenantID,
			ListenerID: uuid.New(),
			Username:   "crb_tx_demo",
			SecretHash: passwordHash,
		},
	}, nil).Once()

	_, err = newAuthVerifier(queries).Verify(context.Background(), &sasl.Credentials{
		AuthenticationID: "crb_tx_demo",
		Password:         "dev-secret",
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "ambiguous credentials")
	queries.AssertExpectations(t)
}

func TestAuthVerifierRejectsDelegatedIdentity(t *testing.T) {
	queries := &dbmocks.MockQuerier{}

	_, err := newAuthVerifier(queries).Verify(context.Background(), &sasl.Credentials{
		AuthorizationID:  "delegate@example.test",
		AuthenticationID: "crb_tx_demo",
		Password:         "dev-secret",
	})
	require.Error(t, err)
	queries.AssertNotCalled(t, "ListListenerCredentialsByUsername", mock.Anything, mock.Anything)
}

func TestSubmissionMetricsRecordLifecycleFailuresAndSizes(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	metrics, err := newMetrics(provider.Meter("test"))
	require.NoError(t, err)

	ctx := context.Background()
	metrics.addActiveSession(ctx, 1)
	metrics.recordAuthFailure(ctx, "plain", "invalid_credentials")
	metrics.recordCommand(ctx, "data", 175*time.Millisecond, "temporary_failure", "invalid_body")
	metrics.recordMessageOutcome(ctx, "transactional", "rejected", "REJECT", false, "invalid_body")
	metrics.recordAcceptedMessage(ctx, "transactional", "delivered", "DELIVER", true, 2, 2, 1536)

	rm := collectMetrics(t, reader)
	active := int64SumMetric(t, rm, metricActiveSessions)
	assert.Len(t, active.DataPoints, 1)
	assert.EqualValues(t, 1, active.DataPoints[0].Value)

	authFailures := int64SumMetric(t, rm, metricAuthFailures)
	assert.Len(t, authFailures.DataPoints, 1)
	assert.EqualValues(t, 1, authFailures.DataPoints[0].Value)
	assert.Equal(t, "PLAIN", stringAttr(t, authFailures.DataPoints[0].Attributes, "auth_mechanism"))
	assert.Equal(t, "invalid_credentials", stringAttr(t, authFailures.DataPoints[0].Attributes, "reason"))

	commandTotals := int64SumMetric(t, rm, metricCommandTotal)
	assert.Len(t, commandTotals.DataPoints, 1)
	assert.EqualValues(t, 1, commandTotals.DataPoints[0].Value)
	assert.Equal(t, "DATA", stringAttr(t, commandTotals.DataPoints[0].Attributes, "command"))
	assert.Equal(t, "temporary_failure", stringAttr(t, commandTotals.DataPoints[0].Attributes, "outcome"))
	assert.Equal(t, "invalid_body", stringAttr(t, commandTotals.DataPoints[0].Attributes, "reason"))

	commandDurations := int64HistogramMetric(t, rm, metricCommandDuration)
	assert.Len(t, commandDurations.DataPoints, 1)
	assert.EqualValues(t, 1, commandDurations.DataPoints[0].Count)
	assert.EqualValues(t, 175, commandDurations.DataPoints[0].Sum)
	assert.Equal(t, "DATA", stringAttr(t, commandDurations.DataPoints[0].Attributes, "command"))
	assert.Equal(t, "temporary_failure", stringAttr(t, commandDurations.DataPoints[0].Attributes, "outcome"))

	acceptedMessages := int64SumMetric(t, rm, metricAcceptedMessages)
	assert.Len(t, acceptedMessages.DataPoints, 1)
	assert.EqualValues(t, 1, acceptedMessages.DataPoints[0].Value)
	assert.Equal(t, "transactional", stringAttr(t, acceptedMessages.DataPoints[0].Attributes, "listener_stream_type"))
	assert.Equal(t, "delivered", stringAttr(t, acceptedMessages.DataPoints[0].Attributes, "disposition"))
	assert.Equal(t, "DELIVER", stringAttr(t, acceptedMessages.DataPoints[0].Attributes, "terminal_action"))

	messageSizes := int64HistogramMetric(t, rm, metricAcceptedMsgSize)
	assert.Len(t, messageSizes.DataPoints, 1)
	assert.EqualValues(t, 1, messageSizes.DataPoints[0].Count)
	assert.EqualValues(t, 1536, messageSizes.DataPoints[0].Sum)
	assert.Equal(t, "transactional", stringAttr(t, messageSizes.DataPoints[0].Attributes, "listener_stream_type"))
	assert.Equal(t, "delivered", stringAttr(t, messageSizes.DataPoints[0].Attributes, "disposition"))

	recipientCounts := int64HistogramMetric(t, rm, metricRecipientCount)
	assert.Len(t, recipientCounts.DataPoints, 1)
	assert.EqualValues(t, 1, recipientCounts.DataPoints[0].Count)
	assert.EqualValues(t, 2, recipientCounts.DataPoints[0].Sum)
	assert.Equal(t, "DELIVER", stringAttr(t, recipientCounts.DataPoints[0].Attributes, "terminal_action"))

	egressTasks := int64SumMetric(t, rm, metricEgressTasks)
	assert.Len(t, egressTasks.DataPoints, 1)
	assert.EqualValues(t, 2, egressTasks.DataPoints[0].Value)
	assert.Equal(t, "transactional", stringAttr(t, egressTasks.DataPoints[0].Attributes, "listener_stream_type"))

	messageOutcomes := int64SumMetric(t, rm, metricMessageOutcomes)
	assert.Len(t, messageOutcomes.DataPoints, 1)
	assert.EqualValues(t, 1, messageOutcomes.DataPoints[0].Value)
	assert.Equal(t, "transactional", stringAttr(t, messageOutcomes.DataPoints[0].Attributes, "listener_stream_type"))
	assert.Equal(t, "rejected", stringAttr(t, messageOutcomes.DataPoints[0].Attributes, "disposition"))
	assert.Equal(t, "REJECT", stringAttr(t, messageOutcomes.DataPoints[0].Attributes, "terminal_action"))
	assert.Equal(t, "invalid_body", stringAttr(t, messageOutcomes.DataPoints[0].Attributes, "reason"))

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

func stringAttr(t *testing.T, attrs attribute.Set, key string) string {
	t.Helper()

	value, ok := attrs.Value(attribute.Key(key))
	require.Truef(t, ok, "attribute %s not found", key)
	return value.AsString()
}

func assertSubmissionMessageID(t *testing.T, value string) {
	t.Helper()

	require.True(t, strings.HasPrefix(value, "<"))
	require.True(t, strings.HasSuffix(value, ">"))
	parts := strings.SplitN(strings.TrimSuffix(strings.TrimPrefix(value, "<"), ">"), "@", 2)
	require.Len(t, parts, 2)
	parsedUUID, err := uuid.Parse(parts[0])
	require.NoError(t, err)
	assert.Equal(t, byte(7), parsedUUID[6]>>4)
	assert.Equal(t, "submit.example.test", parts[1])
}

type staticTenantSuspensionStore struct {
	suspended bool
	err       error
}

type staticAbuseControlStore struct {
	paused bool
	err    error
}

func (s staticAbuseControlStore) IsTenantOutboundAbusePaused(context.Context, uuid.UUID) (bool, error) {
	return s.paused, s.err
}

func (s staticTenantSuspensionStore) IsTenantSuspended(context.Context, uuid.UUID) (bool, error) {
	return s.suspended, s.err
}
