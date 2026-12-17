// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mailfacts

import (
	"strconv"
	"strings"
	"time"

	"uuid"

	"github.com/synqronlabs/raven/mail"

	"corbie.sh/mail/mailaddr"
)

// SchemaV1 is the only fact schema. Fields are additive within a version; a
// removal or a semantic change is a new version, and a published revision
// pins the version it was written against.
const SchemaV1 = "corbie/mail/v1"

// Listener types, matching listeners.listener_type.
const (
	ListenerSubmission = "submission"
	ListenerMTA        = "mta"
)

// MaxBodyTextBytes caps one mail.body:text(max_bytes) read.
const MaxBodyTextBytes = 64 * 1024

// Session is connection metadata.
type Session struct {
	RemoteAddr string `json:"remote_addr"`
	TLSActive  bool   `json:"tls_active"`
	TLSVersion string `json:"tls_version"`
	EHLOName   string `json:"ehlo_name"`
}

// Auth groups SPF, DKIM, DMARC, and ARC verdicts produced by the MTA
// verifier. Scripts cannot forge them, which keeps forward and reply
// prerequisites meaningful.
type Auth struct {
	SPF   SPF   `json:"spf"`
	DKIM  DKIM  `json:"dkim"`
	DMARC DMARC `json:"dmarc"`
	ARC   ARC   `json:"arc"`
}

// SPF is the SPF verification outcome. RecordAuthentic reports whether a
// validating resolver authenticated the checked record.
type SPF struct {
	Status          string `json:"status"`
	Domain          string `json:"domain"`
	Identity        string `json:"identity"`
	Mechanism       string `json:"mechanism"`
	Explanation     string `json:"explanation"`
	RecordAuthentic bool   `json:"record_authentic"`
	Error           string `json:"error"`
}

// DKIM is the aggregate DKIM verification outcome.
type DKIM struct {
	Status         string       `json:"status"`
	AnyPass        bool         `json:"any_pass"`
	AnyAlignedPass bool         `json:"any_aligned_pass"`
	Results        []DKIMResult `json:"results"`
	Error          string       `json:"error"`
}

// DKIMResult is one signature's verification outcome. SignedHeaders are the
// lowercase h= tag names, including names the message omits (oversigning).
type DKIMResult struct {
	Status          string   `json:"status"`
	Domain          string   `json:"domain"`
	Selector        string   `json:"selector"`
	Identity        string   `json:"identity"`
	RecordAuthentic bool     `json:"record_authentic"`
	Error           string   `json:"error"`
	SignedHeaders   []string `json:"signed_headers"`
}

// Covers reports whether any passing signature names header in its h= tag.
// A header is untouchable exactly when a passing signature depends on it.
func (d DKIM) Covers(header string) bool {
	wanted := strings.ToLower(strings.TrimSpace(header))
	for _, result := range d.Results {
		if result.Status != "pass" {
			continue
		}
		for _, signed := range result.SignedHeaders {
			if strings.ToLower(signed) == wanted {
				return true
			}
		}
	}
	return false
}

// DMARC is the DMARC policy evaluation.
type DMARC struct {
	Status          string `json:"status"`
	Reject          bool   `json:"reject"`
	Applied         bool   `json:"applied"`
	AlignedSPFPass  bool   `json:"aligned_spf_pass"`
	AlignedDKIMPass bool   `json:"aligned_dkim_pass"`
	Policy          string `json:"policy"`
	Domain          string `json:"domain"`
	RecordAuthentic bool   `json:"record_authentic"`
	Error           string `json:"error"`
}

// ARC is the ARC chain evaluation.
type ARC struct {
	Status         string `json:"status"`
	OldestPass     int    `json:"oldest_pass"`
	FailedInstance int    `json:"failed_instance"`
	Error          string `json:"error"`
}

// Verdicts are content-scan results.
type Verdicts struct {
	Action        string   `json:"action"`
	Score         float64  `json:"score"`
	RequiredScore float64  `json:"required_score"`
	IsSpam        bool     `json:"is_spam"`
	HasMalware    bool     `json:"has_malware"`
	MalwareNames  []string `json:"malware_names"`
	IsSkipped     bool     `json:"is_skipped"`
	Error         string   `json:"error"`
}

// Facts is everything a script may observe about one invocation. Fields that
// a listener type does not produce stay zero and are reported as absent.
type Facts struct {
	ListenerID          uuid.UUID
	ListenerType        string
	ListenerStream      string
	ListenerDisplayName string
	TenantID            uuid.UUID
	TenantSlug          string

	MessageRef string
	// SizeBytes, BodyBytes, and Has8Bit are known only when the body is
	// spooled before evaluation (MTA). HeaderBytes is always known.
	SizeBytes   int64
	HeaderBytes int64
	BodyBytes   int64
	BodyKnown   bool
	Has8Bit     bool
	BodyType    string

	MailFrom string
	RcptTo   []string
	// Rcpt is the MTA recipient context's single recipient.
	Rcpt string
	// RouteDomain and RouteLocalPart are the MTA route the recipient matched.
	RouteDomain    string
	RouteLocalPart string

	Headers mail.Headers

	Auth     *Auth
	Verdicts *Verdicts
	Session  Session

	ReceivedAt time.Time

	// Content is set only for MTA listeners that opted into body access.
	Content Content
}

// Lookup resolves one fact path for the sandbox getter. Top-level groups
// return a whole map so one host crossing serves every field in the group;
// "headers" returns the ordered [name, value] list; "body.text:<n>" reads the
// body. ok is false when the fact is absent for this listener.
func (f *Facts) Lookup(path string) (any, bool) {
	switch path {
	case "schema", "listener", "tenant", "message", "envelope", "route", "sender", "from", "headers":
		return f.lookupMessage(path)
	case "auth", "verdicts", "session", "received_at":
		return f.lookupSession(path)
	}
	return f.lookupBody(path)
}

// lookupMessage answers the paths about the listener, the tenant, the envelope, and the message's
// headers.
func (f *Facts) lookupMessage(path string) (any, bool) {
	switch path {
	case "schema":
		return SchemaV1, true
	case "listener":
		return map[string]any{
			"id":           f.ListenerID.String(),
			"type":         f.ListenerType,
			"stream":       f.ListenerStream,
			"display_name": f.ListenerDisplayName,
		}, true
	case "tenant":
		return map[string]any{"id": f.TenantID.String(), "slug": f.TenantSlug}, true
	case "message":
		return f.message(), true
	case "envelope":
		envelope := map[string]any{"mail_from": f.MailFrom, "rcpt_to": stringList(f.RcptTo)}
		if f.ListenerType == ListenerMTA {
			envelope["rcpt"] = f.Rcpt
		}
		return envelope, true
	case "route":
		if f.ListenerType != ListenerMTA {
			return nil, false
		}
		return map[string]any{"domain": f.RouteDomain, "local_part": f.RouteLocalPart}, true
	case "sender":
		local, domain := splitAddress(f.MailFrom)
		return map[string]any{"local_part": local, "domain": domain}, true
	case "from":
		return f.from(), true
	case "headers":
		pairs := make([]any, 0, len(f.Headers))
		for _, header := range f.Headers {
			pairs = append(pairs, []any{header.Name, header.Value})
		}
		return pairs, true
	}
	return nil, false
}

// lookupSession answers the paths about authentication, verdicts, the SMTP session, and the
// arrival time.
func (f *Facts) lookupSession(path string) (any, bool) {
	switch path {
	case "auth":
		if f.Auth == nil {
			return nil, false
		}
		return authMap(*f.Auth), true
	case "verdicts":
		if f.Verdicts == nil {
			return nil, false
		}
		return verdictsMap(*f.Verdicts), true
	case "session":
		return map[string]any{
			"remote_addr": f.Session.RemoteAddr,
			"tls_active":  f.Session.TLSActive,
			"tls_version": f.Session.TLSVersion,
			"ehlo_name":   f.Session.EHLOName,
		}, true
	case "received_at":
		at := f.ReceivedAt.UTC()
		return map[string]any{
			"unix":    at.Unix(),
			"yyyy":    at.Format("2006"),
			"mm":      at.Format("01"),
			"dd":      at.Format("02"),
			"hh":      at.Format("15"),
			"weekday": strings.ToLower(at.Weekday().String()),
		}, true
	}
	return nil, false
}

// lookupBody answers body.text:<max bytes>, body.attachments, and body.links, when the message's
// content was parsed.
func (f *Facts) lookupBody(path string) (any, bool) {
	if rest, found := strings.CutPrefix(path, "body.text:"); found {
		if f.Content == nil {
			return nil, false
		}
		maxBytes, err := strconv.Atoi(rest)
		if err != nil || maxBytes < 1 || maxBytes > MaxBodyTextBytes {
			return nil, false
		}
		text, truncated, ok := f.Content.Text(maxBytes)
		if !ok {
			return nil, false
		}
		return map[string]any{"text": text, "truncated": truncated}, true
	}
	switch path {
	case "body.attachments":
		if f.Content == nil {
			return nil, false
		}
		return attachmentsFact(f.Content.Attachments()), true
	case "body.links":
		if f.Content == nil {
			return nil, false
		}
		return linksFact(f.Content.Links()), true
	}
	return nil, false
}

func (f *Facts) message() map[string]any {
	contentType := strings.ToLower(f.Headers.Get("Content-Type"))
	message := map[string]any{
		"ref":             f.MessageRef,
		"header_bytes":    f.HeaderBytes,
		"subject":         f.Headers.Get("Subject"),
		"message_id":      strings.TrimSpace(f.Headers.Get("Message-ID")),
		"date":            strings.TrimSpace(f.Headers.Get("Date")),
		"body_type":       f.BodyType,
		"is_mime":         f.Headers.Get("MIME-Version") != "" || strings.HasPrefix(contentType, "multipart/"),
		"recipient_count": len(f.RcptTo),
	}
	if f.BodyKnown {
		message["size_bytes"] = f.SizeBytes
		message["body_bytes"] = f.BodyBytes
		message["has_8bit"] = f.Has8Bit
	}
	return message
}

func (f *Facts) from() map[string]any {
	count := 0
	first := ""
	for _, header := range f.Headers {
		if strings.EqualFold(header.Name, "From") {
			if count == 0 {
				first = header.Value
			}
			count++
		}
	}
	// The first From header is read as an address list: a header naming several mailboxes still
	// exposes the first, which is the one mail clients show, so a script's From rules apply to it.
	address, mailboxes := "", 0
	if first != "" {
		if list, err := mailaddr.ParseAddressList(first); err == nil && len(list) > 0 {
			address, mailboxes = list[0].String(), len(list)
		}
	}
	local, domain := splitAddress(address)
	return map[string]any{"address": address, "local_part": local, "domain": domain, "count": count, "mailbox_count": mailboxes}
}

func splitAddress(address string) (string, string) {
	address = strings.Trim(strings.TrimSpace(address), "<>")
	at := strings.LastIndexByte(address, '@')
	if at < 0 {
		return address, ""
	}
	return address[:at], strings.ToLower(address[at+1:])
}

func stringList(values []string) []any {
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func authMap(auth Auth) map[string]any {
	results := make([]any, 0, len(auth.DKIM.Results))
	for _, result := range auth.DKIM.Results {
		results = append(results, map[string]any{
			"status":           result.Status,
			"domain":           result.Domain,
			"selector":         result.Selector,
			"identity":         result.Identity,
			"record_authentic": result.RecordAuthentic,
			"error":            result.Error,
			"signed_headers":   stringList(result.SignedHeaders),
		})
	}
	return map[string]any{
		"spf": map[string]any{
			"status":           auth.SPF.Status,
			"domain":           auth.SPF.Domain,
			"identity":         auth.SPF.Identity,
			"mechanism":        auth.SPF.Mechanism,
			"explanation":      auth.SPF.Explanation,
			"record_authentic": auth.SPF.RecordAuthentic,
			"error":            auth.SPF.Error,
		},
		"dkim": map[string]any{
			"status":           auth.DKIM.Status,
			"any_pass":         auth.DKIM.AnyPass,
			"any_aligned_pass": auth.DKIM.AnyAlignedPass,
			"results":          results,
			"error":            auth.DKIM.Error,
		},
		"dmarc": map[string]any{
			"status":            auth.DMARC.Status,
			"reject":            auth.DMARC.Reject,
			"applied":           auth.DMARC.Applied,
			"aligned_spf_pass":  auth.DMARC.AlignedSPFPass,
			"aligned_dkim_pass": auth.DMARC.AlignedDKIMPass,
			"policy":            auth.DMARC.Policy,
			"domain":            auth.DMARC.Domain,
			"record_authentic":  auth.DMARC.RecordAuthentic,
			"error":             auth.DMARC.Error,
		},
		"arc": map[string]any{
			"status":          auth.ARC.Status,
			"oldest_pass":     auth.ARC.OldestPass,
			"failed_instance": auth.ARC.FailedInstance,
			"error":           auth.ARC.Error,
		},
	}
}

func verdictsMap(verdicts Verdicts) map[string]any {
	return map[string]any{
		"action":         verdicts.Action,
		"score":          verdicts.Score,
		"required_score": verdicts.RequiredScore,
		"is_spam":        verdicts.IsSpam,
		"has_malware":    verdicts.HasMalware,
		"malware_names":  stringList(verdicts.MalwareNames),
		"is_skipped":     verdicts.IsSkipped,
		"error":          verdicts.Error,
	}
}

func attachmentsFact(list AttachmentList) map[string]any {
	out := make([]any, 0, len(list.Items))
	for _, attachment := range list.Items {
		out = append(out, map[string]any{
			"filename":     attachment.Filename,
			"content_type": attachment.ContentType,
			"size_bytes":   attachment.SizeBytes,
			"inline":       attachment.Inline,
		})
	}
	return map[string]any{"items": out, "truncated": list.Truncated, "count": list.Count}
}

func linksFact(links Links) map[string]any {
	mismatched := make([]any, 0, len(links.Mismatched))
	for _, mismatch := range links.Mismatched {
		mismatched = append(mismatched, map[string]any{"text_host": mismatch.TextHost, "href_host": mismatch.HrefHost})
	}
	return map[string]any{
		"urls":       stringsFact(links.URLs),
		"hosts":      stringsFact(links.Hosts),
		"mismatched": mismatched,
		// truncated and the counts let a script tell a capped list from a complete one.
		"truncated":        links.Truncated,
		"url_count":        links.URLCount,
		"host_count":       links.HostCount,
		"mismatched_count": links.MismatchedCount,
	}
}

func stringsFact(values []string) []any {
	out := make([]any, 0, len(values))
	for _, value := range values {
		out = append(out, value)
	}
	return out
}
