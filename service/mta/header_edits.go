// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"corbie.sh/routing/actionvalidation"
	"corbie.sh/scratchfs"
)

// maxEditableHeaderBlock bounds the header block read for an inbound header
// edit. Copying a larger block unedited would silently drop the script's
// edits, so the copy fails and the message defers instead.
const maxEditableHeaderBlock = 1 << 20

// copyEditedMessageToSpool copies a spooled message into a task spool file,
// prepending prepend and applying a routing script's header operations.
//
// Edits work on the raw header block, not on a re-serialized parse: every
// field an operation does not name keeps its exact bytes, so a signature over
// any other header (relaxed or simple canonicalization) stays valid. mailpolicy
// has already skipped operations on any header a passing DKIM signature names.
func copyEditedMessageToSpool(spoolRoot, relativePath, sourcePath string, prepend []byte, ops []actionvalidation.ModifyHeaderOperation) (string, int64, error) {
	if len(ops) == 0 {
		return copyRawMessageFileToSpool(spoolRoot, relativePath, sourcePath, prepend)
	}
	source, err := scratchfs.Open(spoolRoot, sourcePath)
	if err != nil {
		return "", 0, fmt.Errorf("open smtp mta source message %q: %w", sourcePath, err)
	}
	defer func() { _ = source.Close() }()

	head, headerEnd, separator, err := readHeaderBlock(source, sourcePath)
	if err != nil {
		return "", 0, err
	}
	block := head[:headerEnd]
	if len(block) > 0 && block[len(block)-1] != '\n' {
		// A header-only message whose last line has no line break: end it so
		// appended fields start on their own line.
		block = append(append([]byte(nil), block...), '\r', '\n')
	}
	edited := editHeaderBlock(block, ops)

	cleanRoot, err := ensureScratchRoot(spoolRoot)
	if err != nil {
		return "", 0, err
	}
	resultPath := filepath.Join(cleanRoot, filepath.FromSlash(strings.TrimSpace(relativePath)))
	if err := os.MkdirAll(filepath.Dir(resultPath), 0o700); err != nil {
		return "", 0, fmt.Errorf("create smtp mta message spool directory for %q: %w", resultPath, err)
	}
	out, err := scratchfs.OpenFile(cleanRoot, resultPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, fmt.Errorf("create smtp mta message spool file %q: %w", resultPath, err)
	}
	total, err := writeParts(out, source, prepend, edited, separator, head[headerEnd+len(separator):])
	if closeErr := out.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(resultPath)
		return "", 0, fmt.Errorf("write edited smtp mta message %q: %w", resultPath, err)
	}
	return resultPath, total, nil
}

// readHeaderBlock reads up to maxEditableHeaderBlock bytes of source and finds where its header
// block ends: the bytes read, the header block's length, and the separator after it.
func readHeaderBlock(source io.Reader, sourcePath string) ([]byte, int, []byte, error) {
	head := make([]byte, maxEditableHeaderBlock)
	n, err := io.ReadFull(source, head)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, 0, nil, fmt.Errorf("read smtp mta message headers %q: %w", sourcePath, err)
	}
	head = head[:n]
	// A short read means the whole message is in head, so a message without a
	// blank line is all headers rather than an oversized header block.
	headerEnd, separator := findHeaderEnd(head, n < maxEditableHeaderBlock)
	if headerEnd < 0 {
		return nil, 0, nil, fmt.Errorf("smtp mta message %q header block exceeds %d bytes", sourcePath, maxEditableHeaderBlock)
	}
	return head, headerEnd, separator, nil
}

// writeParts writes each part, then the rest of rest, and returns the bytes written.
func writeParts(out io.Writer, rest io.Reader, parts ...[]byte) (int64, error) {
	var total int64
	for _, part := range parts {
		written, err := out.Write(part)
		total += int64(written)
		if err != nil {
			return total, err
		}
	}
	copied, err := io.Copy(out, rest)
	return total + copied, err
}

// findHeaderEnd returns the offset of the blank line that ends the header
// block and the separator bytes. A message that starts with a blank line has
// an empty header block. When complete reports that data is the whole message
// and it has no blank line, the whole message is headers with no separator.
// Otherwise -1 means the header block does not fit in data.
func findHeaderEnd(data []byte, complete bool) (int, []byte) {
	switch {
	case bytes.HasPrefix(data, []byte("\r\n")):
		return 0, []byte("\r\n")
	case bytes.HasPrefix(data, []byte("\n")):
		return 0, []byte("\n")
	}
	if i := bytes.Index(data, []byte("\r\n\r\n")); i >= 0 {
		return i + 2, []byte("\r\n")
	}
	if i := bytes.Index(data, []byte("\n\n")); i >= 0 {
		return i + 1, []byte("\n")
	}
	if complete {
		return len(data), nil
	}
	return -1, nil
}

// editHeaderBlock applies operations to raw header fields. A field is a line
// plus its folded continuation lines; untouched fields are copied verbatim.
func editHeaderBlock(block []byte, ops []actionvalidation.ModifyHeaderOperation) []byte {
	fields := splitHeaderFields(block)
	var appended [][]byte
	for _, op := range ops {
		switch op.Op {
		case "remove", "set":
			fields = dropFields(fields, op.Header)
			appended = dropFields(appended, op.Header)
		}
		if op.Op == "set" || op.Op == "append" {
			appended = append(appended, []byte(op.Header+": "+op.Value+"\r\n"))
		}
	}
	out := make([]byte, 0, len(block)+256)
	for _, field := range fields {
		out = append(out, field...)
	}
	for _, field := range appended {
		out = append(out, field...)
	}
	return out
}

func splitHeaderFields(block []byte) [][]byte {
	var fields [][]byte
	start := 0
	for start < len(block) {
		end := start
		for {
			newline := bytes.IndexByte(block[end:], '\n')
			if newline < 0 {
				end = len(block)
				break
			}
			end += newline + 1
			if end >= len(block) || (block[end] != ' ' && block[end] != '\t') {
				break
			}
		}
		fields = append(fields, block[start:end])
		start = end
	}
	return fields
}

func dropFields(fields [][]byte, name string) [][]byte {
	kept := fields[:0:0]
	for _, field := range fields {
		colon := bytes.IndexByte(field, ':')
		if colon > 0 && strings.EqualFold(strings.TrimSpace(string(field[:colon])), name) {
			continue
		}
		kept = append(kept, field)
	}
	return kept
}
