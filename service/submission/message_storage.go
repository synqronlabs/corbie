// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"uuid"

	"corbie.sh/mail/mailbody"
	"corbie.sh/scratchfs"
)

func ensureScratchRoot(root string) (string, error) {
	trimmedRoot := strings.TrimSpace(root)
	if trimmedRoot == "" {
		return "", fmt.Errorf("submission message spool root is empty")
	}

	cleanRoot := filepath.Clean(trimmedRoot)
	if cleanRoot == "." {
		return "", fmt.Errorf("submission message spool root must not resolve to the current directory")
	}

	if err := os.MkdirAll(cleanRoot, 0o700); err != nil {
		return "", fmt.Errorf("create submission message spool root %q: %w", cleanRoot, err)
	}
	return cleanRoot, nil
}

// streamBodyToSpool streams src to a new file at spoolRoot/relativePath and
// returns the absolute path, the number of bytes written, and whether the body
// contains any byte with the high bit set.
func streamBodyToSpool(spoolRoot, relativePath string, src io.Reader) (string, int64, bool, error) {
	cleanRoot, err := ensureScratchRoot(spoolRoot)
	if err != nil {
		return "", 0, false, err
	}

	trimmedRelativePath := strings.TrimSpace(relativePath)
	if trimmedRelativePath == "" {
		return "", 0, false, fmt.Errorf("submission spool relative path is empty")
	}

	finalPath := filepath.Join(cleanRoot, filepath.FromSlash(trimmedRelativePath))
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o700); err != nil {
		return "", 0, false, fmt.Errorf("create submission spool directory for %q: %w", finalPath, err)
	}

	f, err := scratchfs.OpenFile(cleanRoot, finalPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, false, fmt.Errorf("create body spool file %q: %w", finalPath, err)
	}

	sink := mailbody.NewWriter(f)
	n, copyErr := io.Copy(sink, src)
	if closeErr := f.Close(); closeErr != nil && copyErr == nil {
		copyErr = fmt.Errorf("close body spool file %q: %w", finalPath, closeErr)
	}
	if copyErr != nil {
		os.Remove(finalPath) //nolint:errcheck
		return "", 0, false, fmt.Errorf("stream body to spool %q: %w", finalPath, copyErr)
	}

	return finalPath, n, sink.Has8Bit(), nil
}

// writeRenderedMessageFromFile writes headerBlock + CRLF + contents of bodyPath
// to a new file at spoolRoot/relativePath. Returns the absolute path and total
// bytes written.
func writeRenderedMessageFromFile(spoolRoot, relativePath string, headerBlock []byte, bodyPath string) (resultPath string, total int64, err error) {
	cleanRoot, err := ensureScratchRoot(spoolRoot)
	if err != nil {
		return "", 0, err
	}

	trimmedRelativePath := strings.TrimSpace(relativePath)
	if trimmedRelativePath == "" {
		return "", 0, fmt.Errorf("submission spool relative path is empty")
	}

	resultPath = filepath.Join(cleanRoot, filepath.FromSlash(trimmedRelativePath))
	if err := os.MkdirAll(filepath.Dir(resultPath), 0o700); err != nil {
		return "", 0, fmt.Errorf("create submission spool directory for %q: %w", resultPath, err)
	}

	bodyFile, err := scratchfs.Open(cleanRoot, bodyPath)
	if err != nil {
		return "", 0, fmt.Errorf("open body spool file %q: %w", bodyPath, err)
	}
	defer func() {
		if closeErr := bodyFile.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close body spool file %q: %w", bodyPath, closeErr)
		}
	}()

	f, err := scratchfs.OpenFile(cleanRoot, resultPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, fmt.Errorf("create rendered message file %q: %w", resultPath, err)
	}

	total, writeErr := writeMessageParts(f, headerBlock, bodyFile)
	if writeErr == nil {
		if err := f.Sync(); err != nil {
			writeErr = fmt.Errorf("sync rendered message file %q: %w", resultPath, err)
		}
	}

	if closeErr := f.Close(); closeErr != nil && writeErr == nil {
		writeErr = fmt.Errorf("close rendered message file %q: %w", resultPath, closeErr)
	}
	if writeErr == nil {
		if err := syncDirectoryTree(filepath.Dir(resultPath), cleanRoot); err != nil {
			writeErr = err
		}
	}
	if writeErr != nil {
		os.Remove(resultPath) //nolint:errcheck
		return "", 0, fmt.Errorf("write rendered message %q: %w", resultPath, writeErr)
	}

	return resultPath, total, nil
}

// writeMessageParts writes the header block, the blank line, and the body, and returns the bytes
// written.
func writeMessageParts(w io.Writer, headerBlock []byte, body io.Reader) (int64, error) {
	var total int64
	n, err := w.Write(headerBlock)
	total += int64(n)
	if err != nil {
		return total, err
	}
	n, err = io.WriteString(w, "\r\n")
	total += int64(n)
	if err != nil {
		return total, err
	}
	nBody, err := io.Copy(w, body)
	return total + nBody, err
}

// bodyScratchRelativePath returns the relative spool path for the temporary body
// file that is created while processing a single submission.
func bodyScratchRelativePath(tenantID, listenerID uuid.UUID, submissionMessageID string, now time.Time) string {
	submissionToken := sanitizeScratchToken(submissionMessageID)
	if submissionToken == "" {
		submissionToken = uuid.New().String()
	}
	timestamp := now.UTC()
	return fmt.Sprintf(
		"tenants/%s/listeners/%s/%04d/%02d/%02d/%s/body.tmp",
		tenantID,
		listenerID,
		timestamp.Year(),
		timestamp.Month(),
		timestamp.Day(),
		submissionToken,
	)
}

func removeScratchFiles(paths []string) {
	for _, path := range paths {
		trimmedPath := strings.TrimSpace(path)
		if trimmedPath == "" {
			continue
		}
		os.Remove(trimmedPath) //nolint:errcheck
	}
}

func messageScratchRelativePath(tenantID, listenerID uuid.UUID, submissionMessageID, taskMessageID string, now time.Time) string {
	submissionToken := sanitizeScratchToken(submissionMessageID)
	if submissionToken == "" {
		submissionToken = uuid.New().String()
	}

	taskToken := sanitizeScratchToken(taskMessageID)
	if taskToken == "" {
		taskToken = uuid.New().String()
	}

	timestamp := now.UTC()
	return fmt.Sprintf(
		"tenants/%s/listeners/%s/%04d/%02d/%02d/%s/%s-%s.eml",
		tenantID,
		listenerID,
		timestamp.Year(),
		timestamp.Month(),
		timestamp.Day(),
		submissionToken,
		taskToken,
		uuid.New().String(),
	)
}

func sanitizeScratchToken(value string) string {
	token := strings.TrimSpace(strings.Trim(value, "<>"))
	token = strings.ReplaceAll(token, "/", "_")
	token = strings.ReplaceAll(token, `\\`, "_")
	return token
}
