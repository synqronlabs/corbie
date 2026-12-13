// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package policy

import (
	"errors"
	"fmt"
	"net/textproto"
	"strconv"
	"strings"

	"corbie.sh/mail/mailfacts"
	"corbie.sh/routing/actionvalidation"
	"corbie.sh/store/objectkey"
)

// Kind names one staged effect. The string form is the prelude's intent kind
// and the value recorded in outcomes and notification events.
type Kind string

// Non-terminal kinds.
const (
	KindHeaderSet    Kind = "header.set"
	KindHeaderAppend Kind = "header.append"
	KindHeaderRemove Kind = "header.remove"
	KindRecipientAdd Kind = "recipients.add"
	KindArchiveS3    Kind = "archive.s3"
	KindForwardSMTP  Kind = "forward.smtp"
)

// Terminal kinds. At most one is staged per invocation.
const (
	KindDeliverShared    Kind = "deliver.shared"
	KindDeliverDedicated Kind = "deliver.dedicated"
	KindDeliverSmarthost Kind = "deliver.smarthost"
	KindRelaySMTP        Kind = "relay.smtp"
	KindReply            Kind = "reply"
	KindDrop             Kind = "drop"
	KindReject           Kind = "reject"
	KindDefer            Kind = "defer"
)

// Terminal reports whether k ends routing.
func (k Kind) Terminal() bool {
	switch k {
	case KindDeliverShared, KindDeliverDedicated, KindDeliverSmarthost, KindRelaySMTP, KindReply, KindDrop, KindReject, KindDefer:
		return true
	case KindHeaderSet, KindHeaderAppend, KindHeaderRemove, KindRecipientAdd, KindArchiveS3, KindForwardSMTP:
		return false
	}
	return false
}

// Header reports whether k is a header operation.
func (k Kind) Header() bool {
	return k == KindHeaderSet || k == KindHeaderAppend || k == KindHeaderRemove
}

// Defaults for terminal responses when a script omits them.
const (
	DefaultRejectCode     = 550
	DefaultRejectEnhanced = "5.7.1"
	DefaultRejectText     = actionvalidation.DefaultRejectMessage
	DefaultDeferCode      = 451
	DefaultDeferEnhanced  = "4.3.0"
	DefaultDeferText      = "temporarily unable to accept this message; try again later"
	// DefaultDropReason records a listener-type default MTA drop.
	DefaultDropReason = "listener default"
)

// Argument bounds re-checked at execution time. A script argument is
// attacker-controlled input, not trusted output.
const (
	maxHeaderNameBytes = 76
	// maxHeaderValueBytes keeps "Name: value" within the 998-byte line limit.
	maxHeaderValueBytes  = 900
	maxResponseTextBytes = 400
	maxReasonBytes       = 200
)

// singletonHeaders are fields RFC 5322 allows at most once, so a script may
// set or remove them but never append a second instance.
var singletonHeaders = map[string]struct{}{
	"date": {}, "from": {}, "sender": {}, "reply-to": {}, "to": {}, "cc": {}, "bcc": {},
	"message-id": {}, "in-reply-to": {}, "references": {}, "subject": {}, "orig-date": {},
}

// Intent is one staged effect after validation. Only the fields its kind uses
// are set.
type Intent struct {
	Kind     Kind   `json:"kind"`
	Header   string `json:"header,omitempty"`
	Value    string `json:"value,omitempty"`
	Address  string `json:"address,omitempty"`
	Ref      string `json:"ref,omitempty"`
	Pool     string `json:"pool,omitempty"`
	PoolID   string `json:"pool_id,omitempty"`
	Key      string `json:"key,omitempty"`
	Template string `json:"template,omitempty"`
	Code     int    `json:"code,omitempty"`
	Enhanced string `json:"enhanced,omitempty"`
	Text     string `json:"text,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

// SkippedIntent is a non-terminal intent that failed an execution-time check.
// A skip never changes the terminal outcome.
type SkippedIntent struct {
	Intent Intent `json:"intent"`
	Reason string `json:"reason"`
}

// errInvalidEffect marks a script fault caused by an invalid effect argument.
var errInvalidEffect = errors.New("invalid effect")

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errInvalidEffect, fmt.Sprintf(format, args...))
}

// decodeIntent converts one prelude intent map into an Intent.
func decodeIntent(raw any) (Intent, error) {
	fields, ok := raw.(map[string]any)
	if !ok {
		return Intent{}, invalid("intent is %T", raw)
	}
	text := func(key string) string {
		value, _ := fields[key].(string)
		return value
	}
	intent := Intent{
		Kind:     Kind(text("kind")),
		Header:   text("name"),
		Value:    text("value"),
		Address:  text("address"),
		Ref:      text("ref"),
		Pool:     text("pool"),
		Key:      text("key"),
		Template: text("template"),
		Enhanced: text("enhanced"),
		Text:     text("text"),
		Reason:   text("reason"),
	}
	if code, ok := fields["code"].(int64); ok {
		intent.Code = int(code)
	}
	return intent, nil
}

// availableOn reports whether kind may run on listenerType.
func availableOn(kind Kind, listenerType string) bool {
	switch kind {
	case KindHeaderSet, KindHeaderAppend, KindHeaderRemove, KindDrop, KindReject, KindDefer:
		return true
	case KindRecipientAdd, KindDeliverShared, KindDeliverDedicated, KindDeliverSmarthost:
		return listenerType == mailfacts.ListenerSubmission
	case KindArchiveS3, KindForwardSMTP, KindRelaySMTP, KindReply:
		return listenerType == mailfacts.ListenerMTA
	}
	return false
}

// validator checks intents against the listener type, the revision's
// dependency manifest, and the message facts.
type validator struct {
	listenerType string
	deps         Dependencies
	facts        *mailfacts.Facts
}

// check validates one intent. A returned error is a script fault; a non-empty
// skip reason means a non-terminal intent fails an execution-time check and
// is skipped and recorded instead.
func (v validator) check(intent Intent) (Intent, string, error) {
	if !availableOn(intent.Kind, v.listenerType) {
		return intent, "", invalid("%s is not available on %s listeners", intent.Kind, v.listenerType)
	}
	switch intent.Kind {
	case KindHeaderSet, KindHeaderAppend, KindHeaderRemove:
		return v.checkHeader(intent)
	case KindRecipientAdd:
		address, err := actionvalidation.ValidateMailbox(intent.Address, "recipient address")
		if err != nil {
			return intent, "", invalid("corbie.recipients:add: %v", err)
		}
		intent.Address = address
		return intent, "", nil
	case KindArchiveS3:
		if err := v.declared(DepStorage, intent.Ref, "corbie.archive:s3"); err != nil {
			return intent, "", err
		}
		if err := objectkey.Validate(intent.Key); err != nil {
			return intent, "", invalid("corbie.archive:s3 key: %v", err)
		}
		return intent, "", nil
	case KindForwardSMTP:
		if err := v.declared(DepForward, intent.Ref, "corbie.forward:smtp"); err != nil {
			return intent, "", err
		}
		if v.facts == nil || v.facts.Auth == nil || !v.facts.Auth.DKIM.AnyAlignedPass {
			return intent, "forward requires an aligned DKIM pass", nil
		}
		return intent, "", nil
	case KindDeliverShared, KindDrop:
		var err error
		intent.Reason, err = checkReason(intent.Reason)
		return intent, "", err
	case KindDeliverDedicated:
		return v.checkPool(intent, "corbie.deliver:dedicated", true)
	case KindDeliverSmarthost:
		if err := v.declared(DepRelay, intent.Ref, "corbie.deliver:smarthost"); err != nil {
			return intent, "", err
		}
		return v.checkPool(intent, "corbie.deliver:smarthost", false)
	case KindRelaySMTP:
		if err := v.declared(DepRelay, intent.Ref, "corbie.relay:smtp"); err != nil {
			return intent, "", err
		}
		return v.checkPool(intent, "corbie.relay:smtp", false)
	case KindReply:
		if err := v.declared(DepTemplate, intent.Template, "corbie.reply"); err != nil {
			return intent, "", err
		}
		return intent, "", nil
	case KindReject:
		return checkResponse(intent, 5, DefaultRejectCode, DefaultRejectEnhanced, DefaultRejectText)
	case KindDefer:
		return checkResponse(intent, 4, DefaultDeferCode, DefaultDeferEnhanced, DefaultDeferText)
	}
	return intent, "", invalid("unknown effect %q", intent.Kind)
}

func (v validator) declared(kind DepKind, name, effect string) error {
	if strings.TrimSpace(name) == "" {
		return invalid("%s requires a %s name", effect, kind)
	}
	if !v.deps.Declares(kind, name) {
		return invalid("%s names %s %q, which is not declared under deps.%s", effect, kind, name, kind)
	}
	return nil
}

func (v validator) checkPool(intent Intent, effect string, required bool) (Intent, string, error) {
	if intent.Pool == "" {
		if required {
			return intent, "", invalid("%s requires a pool name", effect)
		}
		return intent, "", nil
	}
	if err := v.declared(DepPool, intent.Pool, effect); err != nil {
		return intent, "", err
	}
	poolID, ok := v.deps.PoolIDs[intent.Pool]
	if !ok {
		return intent, "", fmt.Errorf("%w: pool %q has no resolved lease", ErrDependencyUnresolved, intent.Pool)
	}
	intent.PoolID = poolID
	return intent, "", nil
}

func (v validator) checkHeader(intent Intent) (Intent, string, error) {
	name := strings.TrimSpace(intent.Header)
	if name == "" || len(name) > maxHeaderNameBytes {
		return intent, "", invalid("header name must be 1 to %d bytes", maxHeaderNameBytes)
	}
	for _, r := range name {
		if r <= 32 || r >= 127 || r == ':' {
			return intent, "", invalid("header name %q is invalid", name)
		}
	}
	canonical := textproto.CanonicalMIMEHeaderKey(name)
	lower := strings.ToLower(canonical)
	if actionvalidation.IsProtectedModifyHeader(lower) {
		return intent, "", invalid("header %q is protected and cannot be modified", canonical)
	}
	intent.Header = canonical
	if intent.Kind == KindHeaderAppend {
		if _, singleton := singletonHeaders[lower]; singleton {
			return intent, "", invalid("header %q may appear only once; use corbie.header:set", canonical)
		}
	}
	if intent.Kind != KindHeaderRemove {
		if intent.Value == "" || len(intent.Value) > maxHeaderValueBytes {
			return intent, "", invalid("header %q value must be 1 to %d bytes", canonical, maxHeaderValueBytes)
		}
		if err := actionvalidation.ValidateAutoReplyHeaderValue(canonical, intent.Value); err != nil {
			return intent, "", invalid("%v", err)
		}
	} else {
		intent.Value = ""
	}
	// Inbound header edits must not invalidate a passing signature: a header
	// any passing signature names (oversigning included) is untouchable.
	if v.listenerType == mailfacts.ListenerMTA && v.facts != nil && v.facts.Auth != nil && v.facts.Auth.DKIM.Covers(lower) {
		return intent, "header is covered by a passing DKIM signature", nil
	}
	return intent, "", nil
}

func checkReason(reason string) (string, error) {
	reason = strings.TrimSpace(reason)
	if len(reason) > maxReasonBytes {
		return "", invalid("reason exceeds %d bytes", maxReasonBytes)
	}
	if strings.ContainsAny(reason, "\r\n") {
		return "", invalid("reason must not contain line breaks")
	}
	return reason, nil
}

func checkResponse(intent Intent, class int, defaultCode int, defaultEnhanced, defaultText string) (Intent, string, error) {
	effect := "corbie.reject"
	if class == 4 {
		effect = "corbie.defer"
	}
	if intent.Code == 0 {
		intent.Code = defaultCode
	}
	if intent.Code/100 != class {
		return intent, "", invalid("%s code must be %dxx, got %d", effect, class, intent.Code)
	}
	if strings.TrimSpace(intent.Enhanced) == "" {
		intent.Enhanced = defaultEnhanced
	}
	parts := strings.Split(strings.TrimSpace(intent.Enhanced), ".")
	if len(parts) != 3 || parts[0] != strconv.Itoa(class) {
		return intent, "", invalid("%s enhanced code must be %d.x.y, got %q", effect, class, intent.Enhanced)
	}
	for _, part := range parts[1:] {
		if n, err := strconv.Atoi(part); err != nil || n < 0 || n > 999 {
			return intent, "", invalid("%s enhanced code %q is invalid", effect, intent.Enhanced)
		}
	}
	intent.Enhanced = strings.TrimSpace(intent.Enhanced)
	text := strings.TrimSpace(intent.Text)
	if text == "" {
		text = defaultText
	}
	if len(text) > maxResponseTextBytes {
		return intent, "", invalid("%s text exceeds %d bytes", effect, maxResponseTextBytes)
	}
	for i := range len(text) {
		if text[i] < 32 || text[i] > 126 {
			return intent, "", invalid("%s text must be printable ASCII without line breaks", effect)
		}
	}
	intent.Text = text
	var err error
	intent.Reason, err = checkReason(intent.Reason)
	return intent, "", err
}

// ParseEnhanced splits a validated enhanced status code.
func ParseEnhanced(code string) [3]int {
	var out [3]int
	for i, part := range strings.SplitN(code, ".", 3) {
		out[i], _ = strconv.Atoi(part)
	}
	return out
}
