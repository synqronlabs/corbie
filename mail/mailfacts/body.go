// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mailfacts

import (
	"encoding/base64"
	"io"
	"mime/quotedprintable"
	"strings"

	"github.com/synqronlabs/raven/mail"
)

// Bounds for the body walk. A body read never parses more MIME structure than
// this, whatever the script asks for.
const (
	bodyWalkMaxDepth = 8
	bodyWalkMaxParts = 64
)

func decodeTransfer(encoding mail.ContentTransferEncoding, body io.Reader) io.Reader {
	switch strings.ToLower(strings.TrimSpace(string(encoding))) {
	case "quoted-printable":
		return quotedprintable.NewReader(body)
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, newlineStripper{body})
	}
	return body
}

// newlineStripper drops CR and LF so a line-wrapped base64 body decodes.
type newlineStripper struct{ r io.Reader }

// Read copies from the underlying reader with CR and LF removed.
func (n newlineStripper) Read(p []byte) (int, error) {
	for {
		count, err := n.r.Read(p)
		kept := 0
		for _, b := range p[:count] {
			if b != '\r' && b != '\n' {
				p[kept] = b
				kept++
			}
		}
		if kept > 0 || err != nil {
			return kept, err
		}
	}
}
