// Package notify builds and publishes the shared v1 mail notification body.
package notify

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	events "corbie.sh/api/proto/gen/corbie/v1"
	"corbie.sh/config"
	"corbie.sh/mail/mailaddr"
	rawmessage "corbie.sh/rawtoken"
)

// RequestPayload is the v1 body of the listener notification stream's accepted
// event.
// MessageRef is the Corbie-controlled message reference the task carried; for an
// outbound listener it equals the value the submission reply reported as
// message_ref=, so a client can join an event to the submission behind it.
type RequestPayload struct {
	TaskID          string          `json:"task_id"`
	TenantID        string          `json:"tenant_id"`
	ListenerID      string          `json:"listener_id"`
	MessageRef      string          `json:"message_ref,omitempty"`
	Attempt         uint64          `json:"attempt"`
	AcceptedAtUTC   int64           `json:"accepted_at_utc"`
	OccurredAtUTC   int64           `json:"occurred_at_utc"`
	RoutingDecision RoutingDecision `json:"routing_decision"`
	Verdicts        *Verdicts       `json:"verdicts,omitempty"`
	Envelope        Envelope        `json:"envelope"`
	Message         MessageSummary  `json:"message"`
	Headers         []HeaderField   `json:"headers"`
	RawEmail        RawEmail        `json:"raw_email"`
}

// RoutingDecision records what the listener's routing script did for this
// context: the terminal action, the revision, the staged effects, and the
// script's own log lines. A customer reads it to see exactly why a message
// was routed the way it was, including the fault that made the default apply.
type RoutingDecision struct {
	TerminalAction      string          `json:"terminal_action"`
	UsedListenerDefault bool            `json:"used_listener_default"`
	ScriptRevisionID    string          `json:"script_revision_id,omitempty"`
	ScriptRevision      int32           `json:"script_revision,omitempty"`
	Intents             []RoutingIntent `json:"intents"`
	Skipped             []RoutingSkip   `json:"skipped,omitempty"`
	Log                 []string        `json:"log"`
	Fault               *RoutingFault   `json:"fault,omitempty"`
	HTTPCalls           []RoutingHTTP   `json:"http_calls,omitempty"`
}

// RoutingIntent is one effect the script staged and the platform executed.
type RoutingIntent struct {
	Kind     string `json:"kind"`
	Header   string `json:"header,omitempty"`
	Value    string `json:"value,omitempty"`
	Address  string `json:"address,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Pool     string `json:"pool,omitempty"`
	Key      string `json:"key,omitempty"`
	Template string `json:"template,omitempty"`
	Code     int32  `json:"code,omitempty"`
	Enhanced string `json:"enhanced,omitempty"`
	Text     string `json:"text,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// RoutingSkip is a non-terminal effect skipped by an execution-time check.
type RoutingSkip struct {
	Intent RoutingIntent `json:"intent"`
	Reason string        `json:"reason"`
}

// RoutingFault explains why the listener-type default applied.
type RoutingFault struct {
	Reason  string `json:"reason"`
	Message string `json:"message"`
	Line    int32  `json:"line,omitempty"`
}

// RoutingHTTP records one mx.http call without its response body.
type RoutingHTTP struct {
	Endpoint      string `json:"endpoint"`
	Status        int32  `json:"status"`
	DurationMS    int64  `json:"duration_ms"`
	RequestBytes  int32  `json:"request_bytes"`
	ResponseBytes int32  `json:"response_bytes"`
	Error         string `json:"error,omitempty"`
	// Cached reports that an identical earlier call in the same transaction
	// answered this one; the endpoint was called once for both.
	Cached bool `json:"cached,omitempty"`
}

// RoutingDecisionPayload converts the task metadata's routing decision.
func RoutingDecisionPayload(decision *events.RoutingDecision) RoutingDecision {
	out := RoutingDecision{
		TerminalAction:      decision.GetTerminalAction().String(),
		UsedListenerDefault: decision.GetUsedListenerDefault(),
		ScriptRevisionID:    decision.GetScriptRevisionId(),
		ScriptRevision:      decision.GetScriptRevision(),
		Intents:             make([]RoutingIntent, 0, len(decision.GetIntents())),
		Log:                 append([]string{}, decision.GetLog()...),
	}
	for _, intent := range decision.GetIntents() {
		out.Intents = append(out.Intents, routingIntent(intent))
	}
	for _, skipped := range decision.GetSkipped() {
		out.Skipped = append(out.Skipped, RoutingSkip{Intent: routingIntent(skipped.GetIntent()), Reason: skipped.GetReason()})
	}
	if fault := decision.GetFault(); fault != nil {
		out.Fault = &RoutingFault{Reason: fault.GetReason(), Message: fault.GetMessage(), Line: fault.GetLine()}
	}
	for _, call := range decision.GetHttpCalls() {
		out.HTTPCalls = append(out.HTTPCalls, RoutingHTTP{
			Endpoint: call.GetEndpoint(), Status: call.GetStatus(), DurationMS: call.GetDurationMs(),
			RequestBytes: call.GetRequestBytes(), ResponseBytes: call.GetResponseBytes(), Error: call.GetError(),
			Cached: call.GetCached(),
		})
	}
	return out
}

func routingIntent(intent *events.RoutingIntent) RoutingIntent {
	return RoutingIntent{
		Kind: intent.GetKind(), Header: intent.GetHeader(), Value: intent.GetValue(), Address: intent.GetAddress(),
		Ref: intent.GetRef(), Pool: intent.GetPool(), Key: intent.GetKey(), Template: intent.GetTemplate(),
		Code: intent.GetCode(), Enhanced: intent.GetEnhanced(), Text: intent.GetText(), Reason: intent.GetReason(),
	}
}

// Verdicts carries content-scan outcomes with the delivery.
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

// Envelope carries the SMTP envelope sender and recipients.
type Envelope struct {
	MailFrom string   `json:"mail_from"`
	RcptTo   []string `json:"rcpt_to"`
}

// MessageSummary carries parsed RFC 5322 headers.
type MessageSummary struct {
	Subject   string   `json:"subject,omitempty"`
	From      []string `json:"from,omitempty"`
	To        []string `json:"to,omitempty"`
	Cc        []string `json:"cc,omitempty"`
	MessageID string   `json:"message_id,omitempty"`
	Date      string   `json:"date,omitempty"`
}

// HeaderField is one parsed message header name/value pair.
type HeaderField struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// RawEmail carries signed access details for the full raw message.
type RawEmail struct {
	URL          string `json:"url"`
	TokenType    string `json:"token_type"`
	AccessToken  string `json:"access_token"`
	ExpiresAtUTC int64  `json:"expires_at_utc"`
	SizeBytes    int64  `json:"size_bytes"`
	SHA256Hex    string `json:"sha256_hex"`
	ContentType  string `json:"content_type,omitempty"`
}

// BuilderConfig contains the material required to build a signed raw_email link.
type BuilderConfig struct {
	// SpoolRoot is mxRaven's shared spool filesystem, which only BuildAcceptancePayload reads. A
	// builder for messages in the spool leaves it empty.
	SpoolRoot     string
	RawMessageURL string
	Issuer        string
	Audience      string
	TokenTTL      time.Duration
	KeyID         string
	SigningKey    []byte
}

// Builder builds the accepted-event v1 payload including scoped raw-message
// access.
type Builder struct{ cfg BuilderConfig }

// BuilderFromConfig constructs a payload builder from resolved shared mail notification settings.
func BuilderFromConfig(cfg config.MailNotify, spoolRoot string) (*Builder, error) {
	activeKID := strings.TrimSpace(cfg.Signing.ActiveKID)
	for _, key := range cfg.Signing.Keys {
		if strings.TrimSpace(key.KID) == activeKID {
			return NewBuilder(BuilderConfig{
				SpoolRoot:     spoolRoot,
				RawMessageURL: cfg.RawMessageBaseURL,
				Issuer:        cfg.TokenIssuer,
				Audience:      cfg.TokenAudience,
				TokenTTL:      time.Duration(cfg.TokenTTLSeconds) * time.Second,
				KeyID:         key.KID,
				SigningKey:    []byte(key.Secret),
			})
		}
	}
	return nil, fmt.Errorf("mail notification active signing key %q not found", activeKID)
}

// NewBuilder constructs a payload builder. It copies signing key bytes so
// callers may safely discard or reuse their configuration buffer.
func NewBuilder(cfg BuilderConfig) (*Builder, error) {
	cfg.SpoolRoot = strings.TrimSpace(cfg.SpoolRoot)
	cfg.RawMessageURL = strings.TrimSpace(cfg.RawMessageURL)
	cfg.Issuer = strings.TrimSpace(cfg.Issuer)
	cfg.Audience = strings.TrimSpace(cfg.Audience)
	cfg.KeyID = strings.TrimSpace(cfg.KeyID)
	if cfg.RawMessageURL == "" || cfg.Issuer == "" || cfg.Audience == "" || cfg.KeyID == "" || len(cfg.SigningKey) == 0 || cfg.TokenTTL <= 0 {
		return nil, fmt.Errorf("mail notification payload signing configuration is incomplete")
	}
	cfg.SigningKey = append([]byte(nil), cfg.SigningKey...)
	return &Builder{cfg: cfg}, nil
}

// BuildAcceptancePayload assembles and marshals the v1 body for one accepted
// message. MTA listeners receive raw-message access; submission listeners do
// not, and an empty RawEmail keeps the rest of the body identical between them.
func (b *Builder) BuildAcceptancePayload(task *events.AcceptedMessage, attempt uint64, now time.Time, includeRawEmail bool) ([]byte, error) {
	if task == nil || task.GetMetadata() == nil || task.GetPayload() == nil {
		return nil, fmt.Errorf("accepted message metadata and payload are required")
	}
	headers, hash, err := messageHeadersAndHash(task.GetPayload().GetSpoolKey())
	if err != nil {
		return nil, err
	}
	spoolKey := ""
	if includeRawEmail {
		if spoolKey, err = b.spoolKey(task.GetPayload().GetSpoolKey()); err != nil {
			return nil, err
		}
	}
	return b.buildAcceptance(task, headers, storedMessage{hash: hash, spoolKey: spoolKey}, attempt, now, includeRawEmail)
}

// storedMessage is what a raw-message token grants access to: the message's digest, and its key
// when access is included.
type storedMessage struct {
	hash     string
	spoolKey string
}

// BuildStoredAcceptancePayload is BuildAcceptancePayload for a message stored in the spool: the
// task's payload names the stored object by its key, size, and digest, and headers are the stored
// message's headers, which the accepting service still has in scratch.
func (b *Builder) BuildStoredAcceptancePayload(task *events.AcceptedMessage, headers mail.Header, attempt uint64, now time.Time, includeRawEmail bool) ([]byte, error) {
	if task == nil || task.GetMetadata() == nil || task.GetPayload() == nil {
		return nil, fmt.Errorf("accepted message metadata and payload are required")
	}
	payload := task.GetPayload()
	if payload.GetSpoolKey() == "" || len(payload.GetSha256()) != sha256.Size {
		return nil, fmt.Errorf("accepted message is not stored")
	}
	stored := storedMessage{hash: hex.EncodeToString(payload.GetSha256()), spoolKey: payload.GetSpoolKey()}
	return b.buildAcceptance(task, headers, stored, attempt, now, includeRawEmail)
}

func (b *Builder) buildAcceptance(task *events.AcceptedMessage, headers mail.Header, stored storedMessage, attempt uint64, now time.Time, includeRawEmail bool) ([]byte, error) {
	metadata := task.GetMetadata()
	rawEmail := RawEmail{}
	if includeRawEmail {
		var err error
		rawEmail, err = b.rawEmailAccess(task, headers, stored.hash, stored.spoolKey, attempt, now)
		if err != nil {
			return nil, err
		}
	}
	payload := RequestPayload{
		TaskID: metadata.GetTaskId(), TenantID: metadata.GetTenantId(),
		ListenerID: metadata.GetListenerId(), MessageRef: metadata.GetMessageRef(),
		Attempt: attempt, AcceptedAtUTC: metadata.GetAcceptedAtUtc(), OccurredAtUTC: now.UTC().Unix(),
		RoutingDecision: RoutingDecisionPayload(metadata.GetRoutingDecision()),
		Verdicts:        verdictsPayload(task.GetVerdicts()), Envelope: envelopePayload(task.GetPayload().GetEnvelope()),
		Message: messageSummary(headers), Headers: headerFields(headers),
		RawEmail: rawEmail,
	}
	out, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal accepted event payload: %w", err)
	}
	return out, nil
}

// rawEmailAccess mints the signed URL and token granting access to one spooled
// message. The token is scoped to that message alone.
func (b *Builder) rawEmailAccess(task *events.AcceptedMessage, headers mail.Header, hash, spoolKey string, attempt uint64, now time.Time) (RawEmail, error) {
	metadata := task.GetMetadata()
	expires := now.UTC().Add(b.cfg.TokenTTL)
	// Keep the token ID stable for identical task/attempt timestamps so a
	// retried producer serializes the same payload bytes.
	tokenID := uuid.NewSHA1(uuid.NameSpaceURL, []byte(fmt.Sprintf("%s:%d:%d", metadata.GetTaskId(), attempt, now.UTC().Unix()))).String()
	parsedURL, err := url.Parse(b.cfg.RawMessageURL)
	if err != nil {
		return RawEmail{}, fmt.Errorf("mail notification raw message URL is invalid: %w", err)
	}
	parsedURL.Path = strings.TrimRight(parsedURL.Path, "/") + "/messages/" + url.PathEscape(metadata.GetTaskId()) + ".eml"
	parsedURL.RawQuery, parsedURL.Fragment = "", ""
	claims := rawmessage.Claims{
		TaskID: metadata.GetTaskId(), TenantID: metadata.GetTenantId(), ListenerID: metadata.GetListenerId(),
		SpoolKey: spoolKey, SizeBytes: task.GetPayload().GetSizeBytes(), SHA256Hex: hash,
		Issuer: b.cfg.Issuer, Subject: metadata.GetTaskId(), Audience: jwt.ClaimStrings{b.cfg.Audience},
		ExpiresAt: jwt.NewNumericDate(expires), NotBefore: jwt.NewNumericDate(now.UTC().Add(-time.Minute)),
		IssuedAt: jwt.NewNumericDate(now.UTC()), ID: tokenID,
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	token.Header["kid"] = b.cfg.KeyID
	accessToken, err := token.SignedString(b.cfg.SigningKey)
	if err != nil {
		return RawEmail{}, fmt.Errorf("sign raw message access token: %w", err)
	}
	return RawEmail{
		URL: parsedURL.String(), TokenType: "Bearer", AccessToken: accessToken,
		ExpiresAtUTC: expires.Unix(), SizeBytes: task.GetPayload().GetSizeBytes(), SHA256Hex: hash,
		ContentType: mediaType(headers.Get("Content-Type")),
	}, nil
}

func messageHeadersAndHash(path string) (mail.Header, string, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, "", fmt.Errorf("open mail spool file: %w", err)
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return nil, "", fmt.Errorf("hash mail spool file: %w", err)
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, "", fmt.Errorf("rewind mail spool file: %w", err)
	}
	msg, err := mail.ReadMessage(file)
	if err != nil {
		return nil, "", fmt.Errorf("parse mail spool headers: %w", err)
	}
	return msg.Header, hex.EncodeToString(hash.Sum(nil)), nil
}

func (b *Builder) spoolKey(spoolPath string) (string, error) {
	if b.cfg.SpoolRoot == "" {
		return "", fmt.Errorf("mail notification builder has no shared spool root")
	}
	absPath, err := filepath.Abs(filepath.Clean(spoolPath))
	if err != nil {
		return "", fmt.Errorf("mail spool path: %w", err)
	}
	root, err := filepath.Abs(filepath.Clean(b.cfg.SpoolRoot))
	if err != nil {
		return "", fmt.Errorf("mail spool root: %w", err)
	}
	rel, err := filepath.Rel(root, absPath)
	if err != nil {
		return "", fmt.Errorf("mail spool path relative to root: %w", err)
	}
	if rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || rel == ".." || filepath.IsAbs(rel) {
		return "", fmt.Errorf("mail spool path is outside configured root")
	}
	return filepath.ToSlash(rel), nil
}

func verdictsPayload(verdicts *events.MtaVerdicts) *Verdicts {
	if verdicts == nil {
		return nil
	}
	return &Verdicts{Action: verdicts.GetAction(), Score: verdicts.GetScore(), RequiredScore: verdicts.GetRequiredScore(), IsSpam: verdicts.GetIsSpam(), HasMalware: verdicts.GetHasMalware(), MalwareNames: append([]string{}, verdicts.GetMalwareNames()...), IsSkipped: verdicts.GetIsSkipped(), Error: verdicts.GetError()}
}
func envelopePayload(env *events.Envelope) Envelope {
	out := Envelope{MailFrom: env.GetMailFrom(), RcptTo: make([]string, 0, len(env.GetRcptTo()))}
	for _, recipient := range env.GetRcptTo() {
		if recipient != nil {
			out.RcptTo = append(out.RcptTo, recipient.GetAddress())
		}
	}
	return out
}
func messageSummary(header mail.Header) MessageSummary {
	return MessageSummary{Subject: decodeHeader(header.Get("Subject")), From: decodeAddressList(header.Get("From")), To: decodeAddressList(header.Get("To")), Cc: decodeAddressList(header.Get("Cc")), MessageID: strings.TrimSpace(header.Get("Message-ID")), Date: strings.TrimSpace(header.Get("Date"))}
}
func headerFields(header mail.Header) []HeaderField {
	names := make([]string, 0, len(header))
	for name := range header {
		names = append(names, name)
	}
	sort.Strings(names)
	fields := make([]HeaderField, 0, len(header))
	for _, name := range names {
		for _, value := range header[name] {
			fields = append(fields, HeaderField{Name: name, Value: decodeHeader(value)})
		}
	}
	return fields
}
func decodeAddressList(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	addresses, err := mailaddr.ParseAddressList(value)
	if err != nil {
		return []string{decodeHeader(value)}
	}
	out := make([]string, 0, len(addresses))
	for _, address := range addresses {
		out = append(out, mailaddr.Format(address))
	}
	return out
}
func decodeHeader(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	decoded, err := (&mime.WordDecoder{}).DecodeHeader(value)
	if err != nil {
		return value
	}
	return decoded
}
func mediaType(value string) string {
	if value == "" {
		return ""
	}
	parsed, _, err := mime.ParseMediaType(value)
	if err != nil {
		return strings.TrimSpace(value)
	}
	return parsed
}
