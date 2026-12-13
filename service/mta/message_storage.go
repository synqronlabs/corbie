// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"uuid"

	ravenserver "github.com/synqronlabs/raven/server"

	"corbie.sh/mail/mailbody"
	"corbie.sh/scratchfs"
)

type rawMessageReader interface {
	io.Reader
	io.ReaderAt
	io.Closer
}

type rawMessageSource interface {
	Open() (rawMessageReader, error)
}

type fileMessageSource struct {
	root string
	path string
}

// Open implements the Open control-plane operation for the calling tenant.
func (s fileMessageSource) Open() (rawMessageReader, error) {
	if strings.TrimSpace(s.path) == "" {
		return nil, fmt.Errorf("smtp mta message source path is empty")
	}
	reader, err := scratchfs.Open(s.root, s.path)
	if err != nil {
		return nil, fmt.Errorf("open smtp mta message source %q: %w", s.path, err)
	}
	return reader, nil
}

func ensureScratchRoot(root string) (string, error) {
	trimmedRoot := strings.TrimSpace(root)
	if trimmedRoot == "" {
		return "", fmt.Errorf("smtp mta message spool root is empty")
	}

	cleanRoot := filepath.Clean(trimmedRoot)
	if cleanRoot == "." {
		return "", fmt.Errorf("smtp mta message spool root must not resolve to the current directory")
	}

	if err := os.MkdirAll(cleanRoot, 0o700); err != nil {
		return "", fmt.Errorf("create smtp mta message spool root %q: %w", cleanRoot, err)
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
		return "", 0, false, fmt.Errorf("smtp mta spool relative path is empty")
	}

	finalPath := filepath.Join(cleanRoot, filepath.FromSlash(trimmedRelativePath))
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o700); err != nil {
		return "", 0, false, fmt.Errorf("create smtp mta spool directory for %q: %w", finalPath, err)
	}

	f, err := scratchfs.OpenFile(cleanRoot, finalPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, false, fmt.Errorf("create smtp mta spool file %q: %w", finalPath, err)
	}

	sink := mailbody.NewWriter(f)
	n, copyErr := io.Copy(sink, src)
	if closeErr := f.Close(); closeErr != nil && copyErr == nil {
		copyErr = fmt.Errorf("close smtp mta spool file %q: %w", finalPath, closeErr)
	}
	if copyErr != nil {
		os.Remove(finalPath) //nolint:errcheck
		return "", 0, false, fmt.Errorf("stream body to smtp mta spool %q: %w", finalPath, copyErr)
	}

	return finalPath, n, sink.Has8Bit(), nil
}

func mtaBodyScratchRelativePath(sessionID string, now time.Time) string {
	sessionToken := sanitizeScratchToken(sessionID)
	if sessionToken == "" {
		sessionToken = uuid.New().String()
	}

	messageToken := uuid.New().String()
	timestamp := now.UTC()
	return fmt.Sprintf(
		"smtp-mta/%04d/%02d/%02d/%s/%s.body",
		timestamp.Year(),
		timestamp.Month(),
		timestamp.Day(),
		sessionToken,
		messageToken,
	)
}

func mtaMessageScratchRelativePath(sessionID string, now time.Time) string {
	sessionToken := sanitizeScratchToken(sessionID)
	if sessionToken == "" {
		sessionToken = uuid.New().String()
	}

	timestamp := now.UTC()
	return fmt.Sprintf(
		"smtp-mta/%04d/%02d/%02d/%s/%s.eml",
		timestamp.Year(),
		timestamp.Month(),
		timestamp.Day(),
		sessionToken,
		uuid.New().String(),
	)
}

func mtaTaskSpoolRelativePath(tenantID, listenerID uuid.UUID, sessionID, taskID string, now time.Time) string {
	sessionToken := sanitizeScratchToken(sessionID)
	if sessionToken == "" {
		sessionToken = uuid.New().String()
	}

	taskToken := sanitizeScratchToken(taskID)
	if taskToken == "" {
		taskToken = uuid.New().String()
	}

	timestamp := now.UTC()
	return fmt.Sprintf(
		"tenants/%s/listeners/%s/%04d/%02d/%02d/%s/%s.eml",
		tenantID,
		listenerID,
		timestamp.Year(),
		timestamp.Month(),
		timestamp.Day(),
		sessionToken,
		taskToken,
	)
}

func writeRawMessageToSpool(spoolRoot, relativePath string, headers ravenserver.MessageHeaders, bodyPath string) (resultPath string, digest [sha256.Size]byte, err error) {
	cleanRoot, err := ensureScratchRoot(spoolRoot)
	if err != nil {
		return "", digest, err
	}

	trimmedRelativePath := strings.TrimSpace(relativePath)
	if trimmedRelativePath == "" {
		return "", digest, fmt.Errorf("smtp mta message relative path is empty")
	}

	resultPath = filepath.Join(cleanRoot, filepath.FromSlash(trimmedRelativePath))
	if err := os.MkdirAll(filepath.Dir(resultPath), 0o700); err != nil {
		return "", digest, fmt.Errorf("create smtp mta message spool directory for %q: %w", resultPath, err)
	}

	bodyFile, err := scratchfs.Open(cleanRoot, bodyPath)
	if err != nil {
		return "", digest, fmt.Errorf("open smtp mta spool file %q: %w", bodyPath, err)
	}
	defer func() {
		if closeErr := bodyFile.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close smtp mta spool file %q: %w", bodyPath, closeErr)
		}
	}()

	messageFile, err := scratchfs.OpenFile(cleanRoot, resultPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", digest, fmt.Errorf("create smtp mta message spool file %q: %w", resultPath, err)
	}

	// Hash the canonical spool written for verification. The hash of the copy a
	// client can retrieve is derived later, after the Authentication-Results
	// prefix is known, by digestFileWithPrefix.
	contentHash := sha256.New()
	writeErr := writeHeadersAndBody(io.MultiWriter(messageFile, contentHash), headers, bodyFile)
	if err := finishSpoolFile(messageFile, resultPath, cleanRoot, writeErr); err != nil {
		return "", digest, fmt.Errorf("write smtp mta message spool file %q: %w", resultPath, err)
	}

	copy(digest[:], contentHash.Sum(nil))
	return resultPath, digest, nil
}

// writeHeadersAndBody writes the header block, ending it with one blank line, then the body.
func writeHeadersAndBody(w io.Writer, headers ravenserver.MessageHeaders, body io.Reader) error {
	if _, err := w.Write(bytes.TrimRight(headers, "\r\n")); err != nil {
		return err
	}
	if _, err := io.WriteString(w, "\r\n\r\n"); err != nil {
		return err
	}
	_, err := io.Copy(w, body)
	return err
}

// finishSpoolFile makes a written spool file durable: unless writeErr is set, it syncs the file,
// closes it, and syncs its directories up to root. On any failure it removes the file and returns
// the first error.
func finishSpoolFile(f *os.File, path, root string, writeErr error) error {
	err := writeErr
	if err == nil {
		if syncErr := f.Sync(); syncErr != nil {
			err = fmt.Errorf("sync smtp mta message spool file %q: %w", path, syncErr)
		}
	}
	if closeErr := f.Close(); closeErr != nil && err == nil {
		err = fmt.Errorf("close smtp mta message spool file %q: %w", path, closeErr)
	}
	if err == nil {
		err = syncDirectoryTree(filepath.Dir(path), root)
	}
	if err != nil {
		os.Remove(path) //nolint:errcheck
	}
	return err
}

// copyRawMessageFileToSpool copies sourcePath into the task spool, prepending
// prepend when non-empty. The returned total includes the prefix, so downstream
// size and hash claims describe the bytes this copy actually contains.
func copyRawMessageFileToSpool(spoolRoot, relativePath, sourcePath string, prepend []byte) (resultPath string, total int64, err error) {
	cleanRoot, err := ensureScratchRoot(spoolRoot)
	if err != nil {
		return "", 0, err
	}

	trimmedRelativePath := strings.TrimSpace(relativePath)
	if trimmedRelativePath == "" {
		return "", 0, fmt.Errorf("smtp mta message relative path is empty")
	}
	trimmedSourcePath := strings.TrimSpace(sourcePath)
	if trimmedSourcePath == "" {
		return "", 0, fmt.Errorf("smtp mta source message path is empty")
	}

	resultPath = filepath.Join(cleanRoot, filepath.FromSlash(trimmedRelativePath))
	if err := os.MkdirAll(filepath.Dir(resultPath), 0o700); err != nil {
		return "", 0, fmt.Errorf("create smtp mta message spool directory for %q: %w", resultPath, err)
	}

	sourceFile, err := scratchfs.Open(cleanRoot, trimmedSourcePath)
	if err != nil {
		return "", 0, fmt.Errorf("open smtp mta source message %q: %w", trimmedSourcePath, err)
	}
	defer func() {
		if closeErr := sourceFile.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close smtp mta source message %q: %w", trimmedSourcePath, closeErr)
		}
	}()

	messageFile, err := scratchfs.OpenFile(cleanRoot, resultPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", 0, fmt.Errorf("create smtp mta message spool file %q: %w", resultPath, err)
	}

	total, copyErr := io.Copy(messageFile, io.MultiReader(bytes.NewReader(prepend), sourceFile))
	if err := finishSpoolFile(messageFile, resultPath, cleanRoot, copyErr); err != nil {
		return "", 0, fmt.Errorf("copy smtp mta message spool file %q: %w", resultPath, err)
	}

	return resultPath, total, nil
}

// digestFileWithPrefix returns the SHA-256 of prefix followed by the contents of
// path. It identifies the emitted message copy, which differs from the canonical
// spool by the prepended Authentication-Results header.
func digestFileWithPrefix(root, path string, prefix []byte) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := scratchfs.Open(root, path)
	if err != nil {
		return digest, fmt.Errorf("open smtp mta message for digest %q: %w", path, err)
	}
	defer func() { _ = file.Close() }()

	contentHash := sha256.New()
	if _, err := io.Copy(contentHash, io.MultiReader(bytes.NewReader(prefix), file)); err != nil {
		return digest, fmt.Errorf("hash smtp mta message %q: %w", path, err)
	}
	copy(digest[:], contentHash.Sum(nil))
	return digest, nil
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

func sanitizeScratchToken(value string) string {
	token := strings.TrimSpace(strings.Trim(value, "<>"))
	token = strings.ReplaceAll(token, "/", "_")
	token = strings.ReplaceAll(token, `\\`, "_")
	return token
}
