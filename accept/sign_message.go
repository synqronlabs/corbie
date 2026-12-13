// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package accept

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	ravenmail "github.com/synqronlabs/raven/mail"
)

// maxHeaderBytes bounds the header section read from a message to sign it.
const maxHeaderBytes = 1 << 20

// signedMessage is a message as a signer sees it: the stored copy, with the per-recipient headers
// added so far written before it.
type signedMessage struct {
	file       *os.File
	size       int64
	headers    ravenmail.Headers
	acceptedAt time.Time
	prefix     string
}

// withPrefix returns the message with headers written before what it already has.
func (m signedMessage) withPrefix(headers string) signedMessage {
	m.prefix = headers + m.prefix
	return m
}

func (m signedMessage) length() int64 {
	return int64(len(m.prefix)) + m.size
}

func (m signedMessage) reader() io.ReaderAt {
	return prefixedReaderAt{prefix: m.prefix, rest: m.file}
}

// prefixedReaderAt reads prefix followed by rest.
type prefixedReaderAt struct {
	prefix string
	rest   io.ReaderAt
}

func (r prefixedReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("accept: negative read offset")
	}
	n := 0
	if prefixLen := int64(len(r.prefix)); off < prefixLen {
		n = copy(p, r.prefix[off:])
		if n == len(p) {
			return n, nil
		}
		off = prefixLen
	}
	m, err := r.rest.ReadAt(p[n:], off-int64(len(r.prefix)))
	return n + m, err
}

// readHeaderSection reads the header section of the message at the start of file, up to and
// including the blank line that ends it.
func readHeaderSection(file *os.File) (string, error) {
	reader := bufio.NewReader(io.NewSectionReader(file, 0, maxHeaderBytes+1))
	var section strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return "", fmt.Errorf("accept: read message headers: %w", err)
		}
		section.WriteString(line)
		if section.Len() > maxHeaderBytes {
			return "", fmt.Errorf("accept: message headers exceed %d bytes", maxHeaderBytes)
		}
		if line == "\n" || line == "\r\n" {
			return section.String(), nil
		}
	}
}
