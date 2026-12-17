// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mailfacts

import (
	"bytes"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
	"sync"

	"github.com/synqronlabs/raven/mail"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/publicsuffix"
)

// Content bounds. They hold whatever the script asks for, so a hostile message
// cannot make a content read unbounded.
const (
	// MaxAttachments caps the attachments mail.body:attachments() reports.
	MaxAttachments = 32
	// MaxLinkURLs caps the distinct URLs mail.body:links() reports.
	MaxLinkURLs = 64
	// MaxLinkHosts caps the distinct hosts mail.body:links() reports.
	MaxLinkHosts = 32
	// MaxLinkMismatches caps the mismatched links mail.body:links() reports.
	MaxLinkMismatches = 16
	// MaxURLBytes is the longest URL reported; longer ones are omitted without setting truncation.
	MaxURLBytes = 2048
	// maxHTMLBytes caps the HTML part read for text and links.
	maxHTMLBytes = 256 * 1024
)

// Attachment describes one attachment part. Its content is never exposed.
type Attachment struct {
	Filename    string
	ContentType string
	// SizeBytes is the decoded size.
	SizeBytes int64
	// Inline reports Content-Disposition: inline (for example an embedded
	// image) rather than a file attachment.
	Inline bool
}

// AttachmentList is what mail.body:attachments() reports: at most MaxAttachments items, how many
// attachment parts the walk found, and whether the list may be incomplete.
type AttachmentList struct {
	Items []Attachment
	// Count is every attachment part the walk reached, including those past the cap.
	Count int
	// Truncated reports that Items is not every attachment: Count passed the cap, or the walk
	// stopped at its part or depth limit before the end of the message.
	Truncated bool
}

// LinkMismatch is a link whose visible text names a different registrable
// domain than the URL it opens, a common phishing signal.
type LinkMismatch struct {
	TextHost string
	HrefHost string
}

// Links summarizes the web links in a message's text and HTML parts.
type Links struct {
	URLs       []string
	Hosts      []string
	Mismatched []LinkMismatch
	// URLCount, HostCount, and MismatchedCount count everything found, including what is past
	// each list's cap.
	URLCount        int
	HostCount       int
	MismatchedCount int
	// Truncated reports that a list is incomplete: a count passed its cap, a text or HTML part
	// was longer than the bytes read for links, or the walk stopped at its part or depth limit.
	Truncated bool
}

// Content is the decoded message content a routing script may read when its
// listener grants body access. Every method is computed on first use, so a
// script that never reads content costs nothing.
type Content interface {
	// Text returns at most maxBytes of the first text/plain part, or of the
	// text extracted from the first text/html part when there is none.
	// truncated reports that more text exists beyond maxBytes, the 64 KiB text
	// or extracted-HTML limit, the 256 KiB HTML read limit, or an incomplete
	// MIME walk. ok is false when the message has neither.
	Text(maxBytes int) (text string, truncated bool, ok bool)
	// Attachments lists the message's attachment parts, at most
	// MaxAttachments, with their count and a truncation signal.
	Attachments() AttachmentList
	// Links summarizes the links in the text and HTML parts.
	Links() Links
}

// BodyOpener opens the message body for one walk. The caller opens it inside
// its scratch root, so the mail library never names a filesystem path.
type BodyOpener func() (io.ReadCloser, error)

// ContentFromFile returns a Content over a spooled message body. One value is
// shared by every recipient context of the message, so the body is parsed
// once per message, not once per recipient.
func ContentFromFile(headers mail.Headers, open BodyOpener) Content {
	return &spoolContent{headers: headers, open: open}
}

// ContentFromParts returns a Content over already-decoded parts, for the
// simulator's synthesized messages.
func ContentFromParts(text, htmlBody string, attachments []Attachment) Content {
	parts := walkedParts{plain: text, plainFound: text != "", html: htmlBody, htmlFound: htmlBody != ""}
	parts.attachments = append([]Attachment(nil), attachments[:min(len(attachments), MaxAttachments)]...)
	parts.attachmentCount = len(attachments)
	return &staticContent{parts: parts, links: parts.links()}
}

type staticContent struct {
	parts walkedParts
	links Links
}

// Text returns the leading text of the already-decoded parts.
func (c *staticContent) Text(maxBytes int) (string, bool, bool) { return c.parts.text(maxBytes) }

// Attachments lists the attachments the caller supplied.
func (c *staticContent) Attachments() AttachmentList { return c.parts.attachmentList() }

// Links summarizes the links found while decoding the supplied parts.
func (c *staticContent) Links() Links { return c.links }

type spoolContent struct {
	headers mail.Headers
	open    BodyOpener

	textOnce sync.Once
	text     walkedParts

	fullOnce sync.Once
	full     walkedParts
	links    Links
}

// Text stops at the first text/plain part, so the common case reads only the
// start of the body; it walks further only to find an HTML fallback.
func (c *spoolContent) Text(maxBytes int) (string, bool, bool) {
	c.textOnce.Do(func() { c.text = walkBody(c.headers, c.open, false) })
	return c.text.text(maxBytes)
}

// Attachments walks the whole body on first use so every part is seen.
func (c *spoolContent) Attachments() AttachmentList {
	c.walkFull()
	return c.full.attachmentList()
}

// Links walks the whole body on first use, reusing the same walk as
// Attachments.
func (c *spoolContent) Links() Links {
	c.walkFull()
	return c.links
}

func (c *spoolContent) walkFull() {
	c.fullOnce.Do(func() {
		c.full = walkBody(c.headers, c.open, true)
		c.links = c.full.links()
	})
}

// walkedParts is what one bounded MIME walk collected.
type walkedParts struct {
	plain           string
	plainFound      bool
	html            string
	htmlFound       bool
	attachments     []Attachment
	attachmentCount int
	// textCut reports a text/plain or text/html part longer than the bytes read from it.
	textCut bool
	// walkIncomplete reports a walk that stopped before the end of the message: at its part
	// or depth limit, or at malformed MIME.
	walkIncomplete bool
}

func (p walkedParts) attachmentList() AttachmentList {
	return AttachmentList{
		Items:     p.attachments,
		Count:     p.attachmentCount,
		Truncated: p.attachmentCount > len(p.attachments) || p.walkIncomplete,
	}
}

func (p walkedParts) text(maxBytes int) (string, bool, bool) {
	text := p.plain
	truncated := p.textCut || p.walkIncomplete
	if !p.plainFound {
		if !p.htmlFound {
			return "", false, false
		}
		var extractedTruncated bool
		text, extractedTruncated = htmlTextWithTruncation(p.html)
		truncated = truncated || extractedTruncated
	}
	if len(text) > MaxBodyTextBytes {
		text = text[:MaxBodyTextBytes]
		truncated = true
	}
	if len(text) > maxBytes {
		text = text[:maxBytes]
		truncated = true
	}
	return strings.ToValidUTF8(text, ""), truncated, true
}

var errWalkDone = errors.New("body walk done")

// walkBody reads the body's MIME structure within the walk bounds. Without
// full it stops at the first text/plain part; with full it also measures
// attachments and keeps the first text/plain and text/html parts for links.
// A malformed or truncated body yields whatever was collected before it.
func walkBody(headers mail.Headers, open BodyOpener, full bool) walkedParts {
	var parts walkedParts
	if open == nil {
		return parts
	}
	file, err := open()
	if err != nil {
		return parts
	}
	defer func() { _ = file.Close() }()

	walkErr := mail.WalkMIME(headers, file, mail.MIMEWalkOptions{MaxDepth: bodyWalkMaxDepth, MaxParts: bodyWalkMaxParts}, func(part *mail.MIMEWalkPart) error {
		return visitPart(&parts, part, full)
	})
	parts.walkIncomplete = walkErr != nil && !errors.Is(walkErr, errWalkDone)
	return parts
}

// visitPart records one leaf part: an attachment (only for a full walk), the first text/plain part, or
// the first text/html part. A walk that is not full stops after the plain text.
func visitPart(parts *walkedParts, part *mail.MIMEWalkPart, full bool) error {
	if part.IsMultipart() || part.Body == nil {
		return nil
	}
	contentType := strings.ToLower(strings.TrimSpace(part.ContentType))
	disposition := strings.ToLower(strings.TrimSpace(part.Headers.Get("Content-Disposition")))
	isAttachment := part.Filename != "" || strings.HasPrefix(disposition, "attachment")
	body := decodeTransfer(part.ContentTransferEncoding, part.Body)
	switch {
	case isAttachment:
		if full {
			addAttachment(parts, part.Filename, contentType, disposition, body)
		}
	case (contentType == "" || contentType == "text/plain") && !parts.plainFound:
		if err := readPlain(parts, body); err != nil {
			return err
		}
		if !full {
			return errWalkDone
		}
	case contentType == "text/html" && !parts.htmlFound:
		return readHTML(parts, body)
	}
	return nil
}

// readPlain keeps the first plain-text part, up to MaxBodyTextBytes, as valid UTF-8.
func readPlain(parts *walkedParts, body io.Reader) error {
	data, cut, err := readBounded(body, MaxBodyTextBytes)
	if err != nil {
		return err
	}
	parts.plain, parts.plainFound = strings.ToValidUTF8(string(data), "�"), true
	parts.textCut = parts.textCut || cut
	return nil
}

// readHTML keeps the first HTML part, up to maxHTMLBytes.
func readHTML(parts *walkedParts, body io.Reader) error {
	data, cut, err := readBounded(body, maxHTMLBytes)
	if err != nil {
		return err
	}
	parts.html, parts.htmlFound = string(data), true
	parts.textCut = parts.textCut || cut
	return nil
}

// addAttachment counts an attachment and describes the first MaxAttachments, measuring each by
// reading its decoded body.
func addAttachment(parts *walkedParts, filename, contentType, disposition string, body io.Reader) {
	parts.attachmentCount++
	if len(parts.attachments) >= MaxAttachments {
		return
	}
	size, _ := io.Copy(io.Discard, body)
	parts.attachments = append(parts.attachments, Attachment{
		Filename:    strings.ToValidUTF8(filename, ""),
		ContentType: contentType,
		SizeBytes:   size,
		Inline:      strings.HasPrefix(disposition, "inline"),
	})
}

// readBounded reads at most limit bytes and reports whether there were more.
func readBounded(body io.Reader, limit int) ([]byte, bool, error) {
	data, err := io.ReadAll(io.LimitReader(body, int64(limit)+1))
	if err != nil {
		return nil, false, err
	}
	if len(data) > limit {
		return data[:limit], true, nil
	}
	return data, false, nil
}

// htmlText extracts the readable text of an HTML document: text nodes outside
// script, style, and title, with block elements on their own lines and runs of
// whitespace collapsed. Only a start tag opens a skipped element: an unclosed
// head hides nothing, and a self-closing script or style (which the tokenizer,
// like a browser, reads as raw text to the end) is reported rather than
// dropped, so markup cannot hide a body from a classifier.
func htmlText(document string) string {
	text, _ := htmlTextWithTruncation(document)
	return text
}

// htmlTextWithTruncation extracts htmlText up to MaxBodyTextBytes and reports
// whether readable text remains after that extraction limit. Trailing block
// newlines and whitespace are trimmed before deciding.
func htmlTextWithTruncation(document string) (string, bool) {
	var out strings.Builder
	tokenizer := html.NewTokenizer(strings.NewReader(document))
	skipping := false
	for {
		if out.Len() >= MaxBodyTextBytes {
			text := strings.TrimSpace(out.String())
			return text, len(text) > MaxBodyTextBytes || hasReadableHTMLText(tokenizer, skipping)
		}
		tokenType := tokenizer.Next()
		if tokenType == html.ErrorToken {
			text := strings.TrimSpace(out.String())
			return text, len(text) > MaxBodyTextBytes
		}
		skipping = appendHTMLToken(&out, tokenizer, tokenType, skipping)
	}
}

// appendHTMLToken renders one token into out and returns the updated raw-text skip state.
func appendHTMLToken(out *strings.Builder, tokenizer *html.Tokenizer, tokenType html.TokenType, skipping bool) bool {
	switch tokenType {
	case html.StartTagToken:
		name, _ := tokenizer.TagName()
		tag := atom.Lookup(name)
		skipping = rawTextElements[tag]
		if blockElements[tag] {
			out.WriteByte('\n')
		}
	case html.SelfClosingTagToken:
		name, _ := tokenizer.TagName()
		if blockElements[atom.Lookup(name)] {
			out.WriteByte('\n')
		}
	case html.EndTagToken:
		name, _ := tokenizer.TagName()
		tag := atom.Lookup(name)
		if rawTextElements[tag] {
			skipping = false
		}
		if blockElements[tag] {
			out.WriteByte('\n')
		}
	case html.TextToken:
		if !skipping {
			writeCollapsed(out, string(tokenizer.Text()))
		}
	case html.ErrorToken, html.CommentToken, html.DoctypeToken:
	}
	return skipping
}

// hasReadableHTMLText reports whether the rest of the token stream has a
// non-whitespace text node outside a skipped raw-text element.
func hasReadableHTMLText(tokenizer *html.Tokenizer, skipping bool) bool {
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return false
		case html.StartTagToken:
			name, _ := tokenizer.TagName()
			skipping = rawTextElements[atom.Lookup(name)]
		case html.EndTagToken:
			name, _ := tokenizer.TagName()
			if rawTextElements[atom.Lookup(name)] {
				skipping = false
			}
		case html.TextToken:
			if !skipping && strings.TrimSpace(string(tokenizer.Text())) != "" {
				return true
			}
		case html.SelfClosingTagToken, html.CommentToken, html.DoctypeToken:
		}
	}
}

// rawTextElements hold no readable text.
var rawTextElements = map[atom.Atom]bool{atom.Script: true, atom.Style: true, atom.Title: true}

var blockElements = map[atom.Atom]bool{
	atom.Br: true, atom.P: true, atom.Div: true, atom.Li: true, atom.Tr: true, atom.Table: true,
	atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Blockquote: true,
}

func writeCollapsed(out *strings.Builder, text string) {
	fields := strings.Fields(text)
	if len(fields) == 0 {
		return
	}
	if out.Len() > 0 && !strings.HasSuffix(out.String(), "\n") && !strings.HasSuffix(out.String(), " ") {
		out.WriteByte(' ')
	}
	out.WriteString(strings.Join(fields, " "))
}

var (
	plainURLPattern = regexp.MustCompile(`https?://[^\s<>"'()\[\]{}]+`)
	// hostLikePattern finds a domain name in a link's visible text.
	hostLikePattern = regexp.MustCompile(`(?i)\b(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}\b`)
)

// links collects the URLs, hosts, and mismatched anchors of the text and HTML
// parts, deduplicated and capped.
func (p walkedParts) links() Links {
	collector := linkCollector{seenURL: map[string]bool{}, seenHost: map[string]bool{}}
	for _, raw := range plainURLPattern.FindAllString(p.plain, -1) {
		collector.addURL(strings.TrimRight(raw, ".,;:!?"))
	}
	if p.htmlFound {
		collector.addHTML(p.html)
	}
	links := collector.links
	links.Truncated = links.URLCount > len(links.URLs) || links.HostCount > len(links.Hosts) ||
		links.MismatchedCount > len(links.Mismatched) || p.textCut || p.walkIncomplete
	return links
}

type linkCollector struct {
	links    Links
	seenURL  map[string]bool
	seenHost map[string]bool
}

// addURL records an http(s) URL and its host, returning the host ("" when the
// URL is not a usable web link).
func (c *linkCollector) addURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > MaxURLBytes {
		return ""
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	// The seen sets grow past the caps to count distinct values; the walk's byte limits bound them.
	if !c.seenURL[raw] {
		c.seenURL[raw] = true
		c.links.URLCount++
		if len(c.links.URLs) < MaxLinkURLs {
			c.links.URLs = append(c.links.URLs, strings.ToValidUTF8(raw, ""))
		}
	}
	if !c.seenHost[host] {
		c.seenHost[host] = true
		c.links.HostCount++
		if len(c.links.Hosts) < MaxLinkHosts {
			c.links.Hosts = append(c.links.Hosts, strings.ToValidUTF8(host, ""))
		}
	}
	return host
}

func (c *linkCollector) addHTML(document string) {
	tokenizer := html.NewTokenizer(strings.NewReader(document))
	var (
		inAnchor   bool
		anchorHost string
		anchorText bytes.Buffer
	)
	for {
		switch tokenizer.Next() {
		case html.ErrorToken:
			return
		case html.StartTagToken:
			href, isAnchor := anchorHref(tokenizer)
			if !isAnchor {
				continue
			}
			inAnchor, anchorHost = true, c.addURL(href)
			anchorText.Reset()
		case html.TextToken:
			if inAnchor && anchorText.Len() < 1024 {
				anchorText.Write(tokenizer.Text())
			}
		case html.EndTagToken:
			name, _ := tokenizer.TagName()
			if atom.Lookup(name) != atom.A || !inAnchor {
				continue
			}
			inAnchor = false
			c.checkMismatch(anchorText.String(), anchorHost)
		case html.SelfClosingTagToken, html.CommentToken, html.DoctypeToken:
		}
	}
}

// anchorHref reads the current start tag: whether it is an <a>, and its href, empty when absent.
func anchorHref(tokenizer *html.Tokenizer) (string, bool) {
	name, hasAttr := tokenizer.TagName()
	if atom.Lookup(name) != atom.A {
		return "", false
	}
	href := ""
	for hasAttr {
		var key, value []byte
		key, value, hasAttr = tokenizer.TagAttr()
		if string(key) == "href" {
			href = string(value)
		}
	}
	return href, true
}

// checkMismatch records an anchor whose visible text names a domain whose
// registrable domain differs from the one the link opens.
func (c *linkCollector) checkMismatch(text, hrefHost string) {
	if hrefHost == "" {
		return
	}
	textHost := strings.ToLower(hostLikePattern.FindString(text))
	if textHost == "" || registrableDomain(textHost) == registrableDomain(hrefHost) {
		return
	}
	c.links.MismatchedCount++
	if len(c.links.Mismatched) >= MaxLinkMismatches {
		return
	}
	c.links.Mismatched = append(c.links.Mismatched, LinkMismatch{TextHost: textHost, HrefHost: hrefHost})
}

func registrableDomain(host string) string {
	if domain, err := publicsuffix.EffectiveTLDPlusOne(host); err == nil {
		return domain
	}
	return host
}
