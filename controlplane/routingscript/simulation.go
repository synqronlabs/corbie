// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package routingscript

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"uuid"

	"github.com/synqronlabs/raven/mail"

	"corbie.sh/controlplane/tenant"
	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/policy"
	"corbie.sh/routing/recipientsets"
	db "corbie.sh/store/postgres/gen"
)

// SimulationInput is one simulated run's fixture, HTTP stubs, and recipient sets.
type SimulationInput struct {
	Fixture       SimulationFixture
	HTTPStubs     []HTTPStub
	RecipientSets map[string][]string
}

// SimulationFixture is a synthesized message. Omitted fields take neutral defaults; auth and
// verdicts apply to MTA listeners only.
type SimulationFixture struct {
	MailFrom    string
	RcptTo      []string
	Headers     []SimulationHeader
	RemoteAddr  string
	TLSActive   *bool
	EhloName    string
	SizeBytes   *int64
	BodyText    string
	BodyHTML    string
	Attachments []SimulationAttachment
	ReceivedAt  *time.Time
	Auth        map[string]json.RawMessage
	Verdicts    map[string]json.RawMessage
}

// SimulationHeader is one synthesized header field.
type SimulationHeader struct {
	Name  string
	Value string
}

// SimulationAttachment is one synthesized attachment's metadata; its content is never needed.
type SimulationAttachment struct {
	Filename    string
	ContentType string
	SizeBytes   int64
	Inline      bool
}

// HTTPStub is the response an corbie.http call to Endpoint receives. A simulation never performs a
// real request.
type HTTPStub struct {
	Endpoint string
	Status   int
	Body     string
	Headers  map[string]string
	Error    string
}

// Simulate runs a revision in the production sandbox against a synthesized fixture. corbie.http
// answers from the supplied stubs and recipient sets come from the request: a simulation never
// performs a real request, reads workspace mail, or delivers anything.
func (s *Service) Simulate(ctx context.Context, t tenant.Tenant, listenerID uuid.UUID, revision int32, in SimulationInput) (*policy.Outcome, error) {
	listener, err := s.get(ctx, t, listenerID)
	if err != nil {
		return nil, err
	}
	row, err := revisionRow(ctx, s.store, t.ID, listener.ID, revision)
	if err != nil {
		return nil, err
	}
	if !publishable(row) {
		return nil, ErrNotSimulatable
	}
	report, err := policy.Validate(ctx, s.engine, row.Source, listener.ListenerType, nil)
	if err != nil {
		return nil, fmt.Errorf("routingscript: validate revision: %w", err)
	}
	if !report.Valid() {
		return nil, fmt.Errorf("%w: %s", ErrNotSimulatable, firstDiagnostic(report.Diagnostics))
	}
	usesBody, err := policy.UsesBody(row.Source)
	if err != nil {
		return nil, fmt.Errorf("routingscript: inspect revision source: %w", err)
	}
	if usesBody && !listener.ScriptBodyAccess {
		return nil, ErrBodyAccessRequired
	}
	dependencies, err := decodeDependencies(row.Dependencies)
	if err != nil {
		return nil, err
	}
	facts, err := simulationFacts(listener, t.Slug, in.Fixture)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrFixtureInvalid, err)
	}
	sets := recipientsets.Snapshot{}
	if len(in.RecipientSets) > 0 {
		if sets, err = recipientsets.SnapshotFromAddresses(in.RecipientSets); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrFixtureInvalid, err)
		}
	}
	evaluator := policy.NewEvaluator(s.engine)
	outcome, err := evaluator.Evaluate(ctx, policy.Revision{
		ID: row.ID, ListenerID: listener.ID, Number: row.Revision, Bytecode: row.Bytecode, Dependencies: dependencies,
	}, policy.Input{Facts: facts, Sets: sets, HTTP: simulationHTTP(in.HTTPStubs), Trace: true})
	if err != nil {
		if errors.Is(err, policy.ErrDependencyUnresolved) {
			return nil, fmt.Errorf("%w: %w", ErrDependenciesInvalid, err)
		}
		return nil, fmt.Errorf("routingscript: simulate revision: %w", err)
	}
	return outcome, nil
}

// firstDiagnostic returns the first error diagnostic's message, or a generic
// message when the report has none.
func firstDiagnostic(diagnostics []policy.Diagnostic) string {
	for _, diagnostic := range diagnostics {
		if diagnostic.Severity == policy.SeverityError {
			return diagnostic.Message
		}
	}
	return ErrNotSimulatable.Error()
}

// simulationFacts builds the fact model for a simulated run. Omitted fields take neutral
// defaults; auth, verdicts, and body content exist only for MTA listeners.
func simulationFacts(listener db.Listener, tenantSlug string, fixture SimulationFixture) (*mailfacts.Facts, error) {
	rcptTo := fixture.RcptTo
	if len(rcptTo) == 0 {
		rcptTo = []string{"recipient@example.net"}
	}
	headers, headerBytes, err := simulationHeaders(fixture.Headers)
	if err != nil {
		return nil, err
	}
	facts := &mailfacts.Facts{
		ListenerID: listener.ID, ListenerType: listener.ListenerType, ListenerStream: listener.StreamType,
		ListenerDisplayName: listener.DisplayName, TenantID: listener.TenantID, TenantSlug: tenantSlug,
		MessageRef: "simulation-" + uuid.New().String(), HeaderBytes: headerBytes, BodyType: "7BIT",
		MailFrom: simulationMailFrom(fixture.MailFrom), RcptTo: rcptTo, Headers: headers,
		ReceivedAt: simulationReceivedAt(fixture.ReceivedAt),
		Session: mailfacts.Session{
			RemoteAddr: orDefault(fixture.RemoteAddr, "192.0.2.10"),
			TLSActive:  fixture.TLSActive == nil || *fixture.TLSActive,
			TLSVersion: "TLS 1.3",
			EHLOName:   orDefault(fixture.EhloName, "client.example.com"),
		},
	}
	applyBodySize(facts, fixture, headerBytes)
	if listener.ListenerType != mailfacts.ListenerMTA {
		return facts, nil
	}
	applyMTADefaults(facts)
	if err := applyFixtureOverrides(facts, fixture); err != nil {
		return nil, err
	}
	if listener.ScriptBodyAccess {
		facts.Content = simulationContent(fixture)
	}
	return facts, nil
}

// simulationHeaders converts the fixture's headers, refusing one that would split the block.
func simulationHeaders(fixture []SimulationHeader) (mail.Headers, int64, error) {
	headers := make(mail.Headers, 0, len(fixture))
	var headerBytes int64
	for _, header := range fixture {
		if strings.ContainsAny(header.Name+header.Value, "\r\n") {
			return nil, 0, fmt.Errorf("header %q must not contain line breaks", header.Name)
		}
		headers = append(headers, mail.Header{Name: header.Name, Value: header.Value})
		headerBytes += int64(len(header.Name) + len(header.Value) + 4)
	}
	return headers, headerBytes, nil
}

// applyBodySize fills the size facts both listener types produce, since both spool the body
// before the script runs.
func applyBodySize(facts *mailfacts.Facts, fixture SimulationFixture, headerBytes int64) {
	facts.BodyKnown = true
	facts.SizeBytes = headerBytes + int64(len(fixture.BodyText))
	if fixture.SizeBytes != nil {
		facts.SizeBytes = *fixture.SizeBytes
	}
	facts.BodyBytes = facts.SizeBytes - headerBytes
}

// applyMTADefaults fills the facts only an MTA listener produces: the current recipient context
// and the verdict groups a script may branch on. The fixture's recipients all belong to this
// listener, so rcpt_to and recipient_count retain the whole list.
func applyMTADefaults(facts *mailfacts.Facts) {
	facts.Rcpt = facts.RcptTo[0]
	if at := strings.LastIndexByte(facts.Rcpt, '@'); at >= 0 {
		facts.RouteLocalPart = facts.Rcpt[:at]
		facts.RouteDomain = strings.ToLower(facts.Rcpt[at+1:])
	}
	facts.Auth = &mailfacts.Auth{
		SPF:   mailfacts.SPF{Status: "none"},
		DKIM:  mailfacts.DKIM{Status: "none"},
		DMARC: mailfacts.DMARC{Status: "none"},
		ARC:   mailfacts.ARC{Status: "none"},
	}
	facts.Verdicts = &mailfacts.Verdicts{IsSkipped: true}
}

// applyFixtureOverrides applies the caller's auth and verdict overrides by fact field name,
// rejecting unknown fields so a typo is reported.
func applyFixtureOverrides(facts *mailfacts.Facts, fixture SimulationFixture) error {
	if len(fixture.Auth) > 0 {
		if err := applyOverrides(facts.Auth, fixture.Auth); err != nil {
			return fmt.Errorf("auth: %w", err)
		}
	}
	if len(fixture.Verdicts) > 0 {
		facts.Verdicts.IsSkipped = false
		if err := applyOverrides(facts.Verdicts, fixture.Verdicts); err != nil {
			return fmt.Errorf("verdicts: %w", err)
		}
	}
	return nil
}

// simulationContent is the body a script may read. It exists only for an MTA listener that opted
// into body access, exactly as in production.
func simulationContent(fixture SimulationFixture) mailfacts.Content {
	attachments := make([]mailfacts.Attachment, 0, len(fixture.Attachments))
	for _, attachment := range fixture.Attachments {
		attachments = append(attachments, mailfacts.Attachment{
			Filename:    attachment.Filename,
			ContentType: strings.ToLower(attachment.ContentType),
			SizeBytes:   attachment.SizeBytes,
			Inline:      attachment.Inline,
		})
	}
	return mailfacts.ContentFromParts(fixture.BodyText, fixture.BodyHTML, attachments)
}

// applyOverrides decodes a fixture's overrides onto a fact struct by its JSON field names.
func applyOverrides[T any](target *T, overrides map[string]json.RawMessage) error {
	encoded, err := json.Marshal(overrides)
	if err != nil {
		return err
	}
	decoder := json.NewDecoder(strings.NewReader(string(encoded)))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target)
}

// simulationHTTP answers corbie.http from request stubs, by endpoint, in order.
type simulationHTTP []HTTPStub

// Call answers an corbie.http call from the request's stubs; a simulation never performs a real
// request.
func (s simulationHTTP) Call(_ context.Context, request policy.HTTPRequest) policy.HTTPResponse {
	for _, stub := range s {
		if stub.Endpoint != request.Endpoint {
			continue
		}
		if stub.Error != "" {
			return policy.HTTPResponse{Err: stub.Error}
		}
		status := stub.Status
		if status == 0 {
			status = 200
		}
		return policy.HTTPResponse{Status: status, Headers: stub.Headers, Body: []byte(stub.Body)}
	}
	return policy.HTTPResponse{Err: "no simulation stub for endpoint " + request.Endpoint}
}

func simulationMailFrom(value string) string {
	return orDefault(value, "sender@example.com")
}

func simulationReceivedAt(value *time.Time) time.Time {
	if value == nil {
		return time.Now().UTC()
	}
	return *value
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}
