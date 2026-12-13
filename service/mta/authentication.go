// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"context"
	"fmt"
	"mime"
	"net"
	"slices"
	"strings"

	"github.com/synqronlabs/raven/arc"
	"github.com/synqronlabs/raven/dkim"
	"github.com/synqronlabs/raven/dmarc"
	ravendns "github.com/synqronlabs/raven/dns"
	"github.com/synqronlabs/raven/mail"
	"github.com/synqronlabs/raven/spf"
	"golang.org/x/net/publicsuffix"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/mail/mailaddr"
	"corbie.sh/mail/mailfacts"
)

type authenticationVerifier interface {
	Verify(ctx context.Context, input authenticationVerifierInput, headers mail.Headers, rawMessage rawMessageSource) mailfacts.Auth
}

type authenticationVerifierInput struct {
	MailFrom      string
	EHLOName      string
	RemoteAddr    string
	LocalAddr     string
	LocalHostname string
	// SPF, when set, is an SPF result already computed for this exact input
	// before DATA, so Verify skips its own SPF lookups.
	SPF *spfOutcome
}

// spfOutcome is one SPF check's result. SPF depends only on the client IP,
// HELO, and envelope sender, so it can be computed before the message body
// arrives.
type spfOutcome struct {
	received    spf.Received
	domain      string
	explanation string
	authentic   bool
	err         error
}

// spfVerifier is implemented by verifiers that can check SPF on its own, so
// the session can start it while the client is still sending.
type spfVerifier interface {
	VerifySPF(ctx context.Context, input authenticationVerifierInput) spfOutcome
}

type ravenAuthenticationVerifier struct {
	resolver ravendns.Resolver
}

func newAuthenticationVerifier(resolver ravendns.Resolver) authenticationVerifier {
	if resolver == nil {
		resolver = ravendns.NewStdResolver()
	}

	return ravenAuthenticationVerifier{resolver: resolver}
}

// VerifySPF checks the SPF policy for the transaction's client and sender.
func (v ravenAuthenticationVerifier) VerifySPF(ctx context.Context, input authenticationVerifierInput) spfOutcome {
	received, domain, explanation, authentic, err := spf.Verify(ctx, spfResolverAdapter(v), buildSPFArgs(input))
	return spfOutcome{received: received, domain: domain, explanation: explanation, authentic: authentic, err: err}
}

// Verify checks SPF, DKIM, ARC, and DMARC for an accepted message, reusing a
// prefetched SPF result when input carries one.
func (v ravenAuthenticationVerifier) Verify(ctx context.Context, input authenticationVerifierInput, headers mail.Headers, rawMessage rawMessageSource) mailfacts.Auth {
	fromHeader := headers.Get("From")
	spfResult := input.SPF
	if spfResult == nil {
		computed := v.VerifySPF(ctx, input)
		spfResult = &computed
	}
	spfReceived, spfDomain := spfResult.received, spfResult.domain

	var sigs signatureResults
	if rawMessage != nil {
		sigs = v.verifySignatures(ctx, rawMessage)
	}
	dmarcCheck := verifyDMARC(ctx, v.resolver, fromHeader, spfReceived.Result, spfDomain, sigs.dkim)

	return mailfacts.Auth{
		SPF:   newSPFExpressionEnv(spfReceived, spfDomain, spfResult.explanation, spfResult.authentic, spfResult.err),
		DKIM:  newDKIMExpressionEnv(fromHeader, sigs.dkim, sigs.dkimErr),
		DMARC: newDMARCExpressionEnv(dmarcCheck),
		ARC:   newARCExpressionEnv(sigs.arc, sigs.arcErr),
	}
}

// signatureResults are the message's DKIM and ARC verification results.
type signatureResults struct {
	dkim    []dkim.Result
	dkimErr error
	arc     *arc.Result
	arcErr  error
}

// verifySignatures verifies the stored message's DKIM signatures and ARC chain. A failure to read
// the message is each one's error.
func (v ravenAuthenticationVerifier) verifySignatures(ctx context.Context, rawMessage rawMessageSource) signatureResults {
	var sigs signatureResults
	messageReader, err := rawMessage.Open()
	if err != nil {
		sigs.dkimErr = fmt.Errorf("open message source: %w", err)
		sigs.arcErr = sigs.dkimErr
		return sigs
	}
	sigs.dkim, sigs.dkimErr = dkim.VerifyReader(ctx, v.resolver, messageReader)
	sigs.arc, sigs.arcErr = (&arc.Verifier{Resolver: v.resolver}).VerifyReader(ctx, messageReader)
	if closeErr := messageReader.Close(); closeErr != nil {
		wrappedErr := fmt.Errorf("close message source: %w", closeErr)
		if sigs.dkimErr == nil {
			sigs.dkimErr = wrappedErr
		}
		if sigs.arcErr == nil {
			sigs.arcErr = wrappedErr
		}
	}
	return sigs
}

type spfResolverAdapter struct {
	resolver ravendns.Resolver
}

// LookupTXT implements the LookupTXT control-plane operation for the calling tenant.
func (r spfResolverAdapter) LookupTXT(ctx context.Context, name string) ([]string, spf.Result, error) {
	result, err := r.resolver.LookupTXT(ctx, name)
	if err != nil {
		return nil, spf.Result{Authentic: result.Authentic}, err
	}
	return result.Records, spf.Result{Authentic: result.Authentic}, nil
}

// LookupIP implements the LookupIP control-plane operation for the calling tenant.
func (r spfResolverAdapter) LookupIP(ctx context.Context, network, host string) ([]net.IP, spf.Result, error) {
	result, err := r.resolver.LookupIP(ctx, host)
	if err != nil {
		return nil, spf.Result{Authentic: result.Authentic}, err
	}

	if network == "ip" {
		return result.Records, spf.Result{Authentic: result.Authentic}, nil
	}

	filtered := make([]net.IP, 0, len(result.Records))
	for _, ip := range result.Records {
		if network == "ip4" && ip.To4() != nil {
			filtered = append(filtered, ip)
		}
		if network == "ip6" && ip.To4() == nil {
			filtered = append(filtered, ip)
		}
	}
	if len(filtered) == 0 {
		return nil, spf.Result{Authentic: result.Authentic}, spf.ErrDNSNotFound
	}
	return filtered, spf.Result{Authentic: result.Authentic}, nil
}

// LookupMX implements the LookupMX control-plane operation for the calling tenant.
func (r spfResolverAdapter) LookupMX(ctx context.Context, name string) ([]*net.MX, spf.Result, error) {
	result, err := r.resolver.LookupMX(ctx, name)
	if err != nil {
		return nil, spf.Result{Authentic: result.Authentic}, err
	}
	return result.Records, spf.Result{Authentic: result.Authentic}, nil
}

// LookupAddr implements the LookupAddr control-plane operation for the calling tenant.
func (r spfResolverAdapter) LookupAddr(ctx context.Context, addr string) ([]string, spf.Result, error) {
	ip := net.ParseIP(addr)
	if ip == nil {
		return nil, spf.Result{}, spf.ErrDNSError
	}
	result, err := r.resolver.LookupAddr(ctx, ip)
	if err != nil {
		return nil, spf.Result{Authentic: result.Authentic}, err
	}
	return result.Records, spf.Result{Authentic: result.Authentic}, nil
}

func buildSPFArgs(input authenticationVerifierInput) spf.Args {
	mailFromLocal, mailFromDomain := splitEnvelopeAddress(input.MailFrom)
	helloDomain := strings.TrimSpace(input.EHLOName)

	return spf.Args{
		RemoteIP:       parseIPFromAddr(input.RemoteAddr),
		MailFromDomain: mailFromDomain,
		MailFromLocal:  mailFromLocal,
		HelloDomain:    helloDomain,
		HelloIsIP:      isIPLiteral(helloDomain),
		LocalIP:        parseIPFromAddr(input.LocalAddr),
		LocalHostname:  strings.TrimSpace(input.LocalHostname),
	}
}

func splitEnvelopeAddress(value string) (local, domain string) {
	trimmed := strings.TrimSpace(value)
	trimmed = strings.TrimPrefix(trimmed, "<")
	trimmed = strings.TrimSuffix(trimmed, ">")
	if trimmed == "" {
		return "", ""
	}

	parts := strings.SplitN(trimmed, "@", 2)
	if len(parts) != 2 {
		return "", ""
	}
	return strings.TrimSpace(parts[0]), strings.ToLower(strings.TrimSpace(parts[1]))
}

func parseIPFromAddr(value string) net.IP {
	host, _, err := net.SplitHostPort(strings.TrimSpace(value))
	if err != nil {
		host = strings.TrimSpace(value)
	}
	host = strings.Trim(host, "[]")
	if host == "" {
		return nil
	}
	return net.ParseIP(host)
}

func isIPLiteral(value string) bool {
	trimmed := strings.Trim(strings.TrimSpace(value), "[]")
	if trimmed == "" {
		return false
	}
	return net.ParseIP(trimmed) != nil
}

func newSPFExpressionEnv(received spf.Received, domain, explanation string, authentic bool, verifyErr error) mailfacts.SPF {
	env := mailfacts.SPF{
		Status:          string(received.Result),
		Domain:          domain,
		Identity:        received.Identity,
		Mechanism:       received.Mechanism,
		Explanation:     explanation,
		RecordAuthentic: authentic,
		Error:           errorString(verifyErr),
	}
	if env.Error == "" {
		env.Error = received.Problem
	}
	return env
}

func newDKIMExpressionEnv(fromHeader string, results []dkim.Result, verifyErr error) mailfacts.DKIM {
	env := mailfacts.DKIM{
		Status: string(dkim.StatusNone),
		Error:  errorString(verifyErr),
	}

	if len(results) == 0 {
		if verifyErr != nil {
			env.Status = string(dkim.StatusPermerror)
		}
		return env
	}

	status := dkim.StatusNone
	for _, result := range results {
		mapped := mailfacts.DKIMResult{
			Status:          string(result.Status),
			RecordAuthentic: result.RecordAuthentic,
			Error:           errorString(result.Err),
		}
		if result.Signature != nil {
			mapped.Domain = result.Signature.Domain
			mapped.Selector = result.Signature.Selector
			mapped.Identity = result.Signature.Identity
			// The h= names decide which headers a routing script may edit:
			// a header any passing signature names is untouchable.
			for _, name := range result.Signature.SignedHeaders {
				mapped.SignedHeaders = append(mapped.SignedHeaders, strings.ToLower(strings.TrimSpace(name)))
			}
		}
		env.Results = append(env.Results, mapped)

		if result.Status == dkim.StatusPass {
			env.AnyPass = true
		}
		status = dkimAggregateStatus(status, result.Status)
	}

	env.AnyAlignedPass = hasAlignedDKIMPass(fromHeader, results)
	env.Status = string(status)
	return env
}

func hasAlignedDKIMPass(fromHeader string, results []dkim.Result) bool {
	fromDomain, err := dmarc.ExtractFromDomain(fromHeader)
	if err != nil {
		return false
	}

	_, dkimAligned := dmarc.CheckAlignment(fromDomain, spf.StatusNone, "", results, dmarc.AlignRelaxed, dmarc.AlignRelaxed)
	return dkimAligned
}

func dkimAggregateStatus(current, next dkim.Status) dkim.Status {
	if current == dkim.StatusPass || next == dkim.StatusPass {
		return dkim.StatusPass
	}
	if current == dkim.StatusTemperror || next == dkim.StatusTemperror {
		return dkim.StatusTemperror
	}
	if current == dkim.StatusPermerror || next == dkim.StatusPermerror {
		return dkim.StatusPermerror
	}
	if current == dkim.StatusPolicy || next == dkim.StatusPolicy {
		return dkim.StatusPolicy
	}
	if current == dkim.StatusFail || next == dkim.StatusFail {
		return dkim.StatusFail
	}
	if current == dkim.StatusNeutral || next == dkim.StatusNeutral {
		return dkim.StatusNeutral
	}
	return next
}

// dmarcCheck is the DMARC result for a message and the From domain it was evaluated for.
type dmarcCheck struct {
	result     dmarc.Result
	applied    bool
	fromDomain string
}

// verifyDMARC evaluates DMARC for every distinct domain in the From header and keeps the worst
// result (RFC 7489 section 6.6.1). Raven refuses a From header with several addresses, which
// would leave such a message with no usable result, so a spoofed first mailbox could hide behind a
// second one.
func verifyDMARC(ctx context.Context, resolver ravendns.Resolver, fromHeader string, spfStatus spf.Status, spfDomain string, dkimResults []dkim.Result) dmarcCheck {
	domains := fromHeaderDomains(fromHeader)
	if len(domains) == 0 {
		// A missing or unparsable From header: Raven reports why.
		applied, result := dmarc.VerifyMail(ctx, resolver, fromHeader, spfStatus, spfDomain, dkimResults, false)
		return dmarcCheck{result: result, applied: applied}
	}
	var worst dmarcCheck
	for i, domain := range domains {
		applied, result := dmarc.Verify(ctx, resolver, dmarc.VerifyArgs{
			FromDomain: domain, SPFResult: spfStatus, SPFDomain: spfDomain, DKIMResults: dkimResults,
		}, false)
		check := dmarcCheck{result: result, applied: applied, fromDomain: domain}
		if i == 0 || dmarcSeverity(check.result.Status) > dmarcSeverity(worst.result.Status) {
			worst = check
		}
	}
	return worst
}

// fromHeaderDomains returns the distinct lowercase domains of a From address list, or nil when
// the header does not parse.
func fromHeaderDomains(fromHeader string) []string {
	addresses, err := mailaddr.ParseAddressList(fromHeader)
	if err != nil {
		return nil
	}
	domains := make([]string, 0, len(addresses))
	for _, address := range addresses {
		domain := strings.ToLower(address.Domain)
		if domain != "" && !slices.Contains(domains, domain) {
			domains = append(domains, domain)
		}
	}
	return domains
}

// dmarcSeverity orders results from best to worst: a failure for any From domain decides.
func dmarcSeverity(status dmarc.Status) int {
	switch status {
	case dmarc.StatusPass:
		return 0
	case dmarc.StatusNone:
		return 1
	case dmarc.StatusPermerror:
		return 2
	case dmarc.StatusTemperror:
		return 3
	default:
		return 4
	}
}

func newDMARCExpressionEnv(check dmarcCheck) mailfacts.DMARC {
	result := check.result
	env := mailfacts.DMARC{
		Status:          string(result.Status),
		Reject:          result.Reject,
		Applied:         check.applied,
		AlignedSPFPass:  result.AlignedSPFPass,
		AlignedDKIMPass: result.AlignedDKIMPass,
		Domain:          result.Domain,
		RecordAuthentic: result.RecordAuthentic,
		Error:           errorString(result.Err),
	}

	if result.Record == nil {
		return env
	}
	if check.fromDomain == "" {
		env.Policy = string(result.Record.Policy)
		return env
	}

	env.Policy = string(result.Record.EffectivePolicy(!strings.EqualFold(check.fromDomain, result.Domain)))
	return env
}

func newARCExpressionEnv(result *arc.Result, verifyErr error) mailfacts.ARC {
	env := mailfacts.ARC{
		Status: string(arc.StatusNone),
		Error:  errorString(verifyErr),
	}
	if result == nil {
		if verifyErr != nil {
			env.Status = string(arc.StatusFail)
		}
		return env
	}

	env.Status = string(result.Status)
	env.OldestPass = result.OldestPass
	env.FailedInstance = result.FailedInstance
	if env.Error == "" {
		env.Error = errorString(result.Err)
	}
	return env
}

func newForwardArcSealContext(auth mailfacts.Auth) *events.ArcSealContext {
	return &events.ArcSealContext{
		AuthenticationResults: formatAuthenticationResults(auth),
		ChainValidation:       toArcChainValidationStatus(auth.ARC),
	}
}

type inboundDSNAuthorization struct {
	Allowed bool
	Method  events.InboundDsnAuthorization
}

func authorizeInboundDSN(mailFrom string, headers mail.Headers, auth mailfacts.Auth) inboundDSNAuthorization {
	parsed, err := mailaddr.ParseEnvelope(mailFrom)
	if err != nil || strings.TrimSpace(parsed.LocalPart) == "" || strings.TrimSpace(parsed.Domain) == "" {
		return inboundDSNAuthorization{}
	}
	if isAutoSubmitted(headers) || isDeliveryStatusReport(headers) {
		return inboundDSNAuthorization{}
	}

	mailFromDomain := normalizeAuthDomain(parsed.Domain)
	if strings.EqualFold(strings.TrimSpace(auth.SPF.Status), string(spf.StatusPass)) &&
		strings.EqualFold(strings.TrimSpace(auth.SPF.Identity), "mailfrom") &&
		normalizeAuthDomain(auth.SPF.Domain) == mailFromDomain {
		return inboundDSNAuthorization{Allowed: true, Method: events.InboundDsnAuthorization_INBOUND_DSN_AUTHORIZATION_SPF_MAILFROM}
	}
	for _, result := range auth.DKIM.Results {
		if strings.EqualFold(strings.TrimSpace(result.Status), string(dkim.StatusPass)) && domainsAlign(mailFromDomain, result.Domain) {
			return inboundDSNAuthorization{Allowed: true, Method: events.InboundDsnAuthorization_INBOUND_DSN_AUTHORIZATION_DKIM_MAILFROM_ALIGNED}
		}
	}
	return inboundDSNAuthorization{}
}

// isAutoSubmitted reports whether any Auto-Submitted header marks the message automatic.
func isAutoSubmitted(headers mail.Headers) bool {
	for _, value := range headers.GetAll("Auto-Submitted") {
		autoSubmitted := strings.ToLower(strings.TrimSpace(value))
		if autoSubmitted != "" && autoSubmitted != "no" {
			return true
		}
	}
	return false
}

// isDeliveryStatusReport reports whether the message is itself a delivery status notification.
func isDeliveryStatusReport(headers mail.Headers) bool {
	for _, value := range headers.GetAll("Content-Type") {
		mediaType, params, err := mime.ParseMediaType(value)
		if err != nil || !strings.EqualFold(mediaType, "multipart/report") {
			continue
		}
		reportType := strings.ToLower(strings.TrimSpace(params["report-type"]))
		if reportType == "delivery-status" || reportType == "global-delivery-status" {
			return true
		}
	}
	return false
}

func domainsAlign(left, right string) bool {
	left = normalizeAuthDomain(left)
	right = normalizeAuthDomain(right)
	if left == "" || right == "" {
		return false
	}
	if left == right {
		return true
	}
	leftOrg, leftErr := publicsuffix.EffectiveTLDPlusOne(left)
	rightOrg, rightErr := publicsuffix.EffectiveTLDPlusOne(right)
	return leftErr == nil && rightErr == nil && strings.EqualFold(leftOrg, rightOrg)
}

func normalizeAuthDomain(value string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(value), "."))
}

func toArcChainValidationStatus(result mailfacts.ARC) events.ArcChainValidationStatus {
	switch strings.ToLower(strings.TrimSpace(result.Status)) {
	case string(arc.StatusPass):
		return events.ArcChainValidationStatus_ARC_CHAIN_VALIDATION_STATUS_PASS
	case string(arc.StatusFail):
		return events.ArcChainValidationStatus_ARC_CHAIN_VALIDATION_STATUS_FAIL
	default:
		return events.ArcChainValidationStatus_ARC_CHAIN_VALIDATION_STATUS_NONE
	}
}

func formatAuthenticationResults(auth mailfacts.Auth) string {
	parts := make([]string, 0, 4+len(auth.DKIM.Results))
	if spfResult := formatSPFAuthenticationResult(auth.SPF); spfResult != "" {
		parts = append(parts, spfResult)
	}
	parts = append(parts, formatDKIMAuthenticationResults(auth.DKIM)...)
	if dmarcResult := formatDMARCAuthenticationResult(auth.DMARC); dmarcResult != "" {
		parts = append(parts, dmarcResult)
	}
	if arcResult := formatARCAuthenticationResult(auth.ARC); arcResult != "" {
		parts = append(parts, arcResult)
	}
	return strings.Join(parts, "; ")
}

// formatAuthenticationResultsHeader renders the RFC 8601 Authentication-Results
// header identifying this MTA as the verifier. The result is folded with a
// trailing CRLF so it can be prepended to a spooled message. It returns empty
// when no assessment was recorded or the configured authserv-id is not a valid
// domain.
func formatAuthenticationResultsHeader(authServID string, auth mailfacts.Auth) string {
	results := formatAuthenticationResults(auth)
	authServID = normalizeAuthenticationServiceID(authServID)
	if results == "" || authServID == "" {
		return ""
	}
	return string(mail.FoldHeader("Authentication-Results", sanitizeHeaderValue(authServID+"; "+results)))
}

func normalizeAuthenticationServiceID(value string) string {
	value = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
	if value == "" {
		return ""
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.':
		default:
			return ""
		}
	}
	return value
}

// authenticationResultValue returns value when it can appear unquoted as an
// RFC 8601 property value. Values containing whitespace, separators, or
// property characters are dropped rather than quoted, so an attacker-controlled
// DKIM tag cannot inject a second property into the header.
func authenticationResultValue(value string, allowAt bool) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case r == '.', r == '-', r == '_', r == '+':
		case r == '@' && allowAt:
		default:
			return ""
		}
	}
	return value
}

// sanitizeHeaderValue removes characters that would inject header structure.
func sanitizeHeaderValue(value string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\r', '\n', 0:
			return -1
		default:
			return r
		}
	}, value)
}

func formatSPFAuthenticationResult(result mailfacts.SPF) string {
	status := authenticationMethodStatus(result.Status)
	parts := []string{"spf=" + status}
	if domain := authenticationResultValue(result.Domain, false); domain != "" {
		switch strings.ToLower(strings.TrimSpace(result.Identity)) {
		case "helo":
			parts = append(parts, "smtp.helo="+domain)
		default:
			parts = append(parts, "smtp.mailfrom="+domain)
		}
	}
	return strings.Join(parts, " ")
}

func formatDKIMAuthenticationResults(result mailfacts.DKIM) []string {
	status := authenticationMethodStatus(result.Status)
	if len(result.Results) == 0 {
		return []string{"dkim=" + status}
	}

	parts := make([]string, 0, len(result.Results))
	for _, signatureResult := range result.Results {
		entry := []string{"dkim=" + authenticationMethodStatus(signatureResult.Status)}
		if domain := authenticationResultValue(signatureResult.Domain, false); domain != "" {
			entry = append(entry, "header.d="+domain)
		}
		if selector := authenticationResultValue(signatureResult.Selector, false); selector != "" {
			entry = append(entry, "header.s="+selector)
		}
		if identity := authenticationResultValue(signatureResult.Identity, true); identity != "" {
			entry = append(entry, "header.i="+identity)
		}
		parts = append(parts, strings.Join(entry, " "))
	}
	return parts
}

func formatDMARCAuthenticationResult(result mailfacts.DMARC) string {
	parts := []string{"dmarc=" + authenticationMethodStatus(result.Status)}
	if domain := authenticationResultValue(result.Domain, false); domain != "" {
		parts = append(parts, "header.from="+domain)
	}
	return strings.Join(parts, " ")
}

func formatARCAuthenticationResult(result mailfacts.ARC) string {
	return "arc=" + authenticationMethodStatus(result.Status)
}

func authenticationMethodStatus(status string) string {
	trimmed := strings.ToLower(strings.TrimSpace(status))
	if trimmed == "" {
		return "none"
	}
	return trimmed
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
