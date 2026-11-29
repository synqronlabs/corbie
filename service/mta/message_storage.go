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

	"github.com/google/uuid"
	ravenserver "github.com/synqronlabs/raven/server"

	"corbie.sh/mail/mailbody"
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
	path string
}

// Open implements the Open control-plane operation for the calling tenant.
func (s fileMessageSource) Open() (rawMessageReader, error) {
	if strings.TrimSpace(s.path) == "" {
		return nil, fmt.Errorf("smtp mta message source path is empty")
	}
	reader, err := os.Open(s.path)
	if err != nil {
		return nil, fmt.Errorf("open smtp mta message source %q: %w", s.path, err)
	}
	return reader, nil
}

func ensureMessageSpoolRoot(root string) (string, error) {
	trimmedRoot := strings.TrimSpace(root)
	if trimmedRoot == "" {
		return "", fmt.Errorf("smtp mta message spool root is empty")
	}

	cleanRoot := filepath.Clean(trimmedRoot)
	if cleanRoot == "." {
		return "", fmt.Errorf("smtp mta message spool root must not resolve to the current directory")
	}

	if err := os.MkdirAll(cleanRoot, 0o750); err != nil {
		return "", fmt.Errorf("create smtp mta message spool root %q: %w", cleanRoot, err)
	}
	return cleanRoot, nil
}

// streamBodyToSpool streams src to a new file at spoolRoot/relativePath and
// returns the absolute path, the number of bytes written, and whether the body
// contains any byte with the high bit set.
func streamBodyToSpool(spoolRoot, relativePath string, src io.Reader) (string, int64, bool, error) {
	cleanRoot, err := ensureMessageSpoolRoot(spoolRoot)
	if err != nil {
		return "", 0, false, err
	}

	trimmedRelativePath := strings.TrimSpace(relativePath)
	if trimmedRelativePath == "" {
		return "", 0, false, fmt.Errorf("smtp mta spool relative path is empty")
	}

	finalPath := filepath.Join(cleanRoot, filepath.FromSlash(trimmedRelativePath))
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o750); err != nil {
		return "", 0, false, fmt.Errorf("create smtp mta spool directory for %q: %w", finalPath, err)
	}

	f, err := os.OpenFile(finalPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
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

func mtaBodySpoolRelativePath(sessionID string, now time.Time) string {
	sessionToken := sanitizeSpoolToken(sessionID)
	if sessionToken == "" {
		sessionToken = uuid.NewString()
	}

	messageToken := uuid.NewString()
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

func mtaMessageSpoolRelativePath(sessionID string, now time.Time) string {
	sessionToken := sanitizeSpoolToken(sessionID)
	if sessionToken == "" {
		sessionToken = uuid.NewString()
	}

	timestamp := now.UTC()
	return fmt.Sprintf(
		"smtp-mta/%04d/%02d/%02d/%s/%s.eml",
		timestamp.Year(),
		timestamp.Month(),
		timestamp.Day(),
		sessionToken,
		uuid.NewString(),
	)
}

func mtaTaskSpoolRelativePath(tenantID, listenerID uuid.UUID, sessionID, taskID string, now time.Time) string {
	sessionToken := sanitizeSpoolToken(sessionID)
	if sessionToken == "" {
		sessionToken = uuid.NewString()
	}

	taskToken := sanitizeSpoolToken(taskID)
	if taskToken == "" {
		taskToken = uuid.NewString()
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
	cleanRoot, err := ensureMessageSpoolRoot(spoolRoot)
	if err != nil {
		return "", digest, err
	}

	trimmedRelativePath := strings.TrimSpace(relativePath)
	if trimmedRelativePath == "" {
		return "", digest, fmt.Errorf("smtp mta message relative path is empty")
	}

	resultPath = filepath.Join(cleanRoot, filepath.FromSlash(trimmedRelativePath))
	if err := os.MkdirAll(filepath.Dir(resultPath), 0o750); err != nil {
		return "", digest, fmt.Errorf("create smtp mta message spool directory for %q: %w", resultPath, err)
	}

	bodyFile, err := os.Open(bodyPath)
	if err != nil {
		return "", digest, fmt.Errorf("open smtp mta spool file %q: %w", bodyPath, err)
	}
	defer func() {
		if closeErr := bodyFile.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close smtp mta spool file %q: %w", bodyPath, closeErr)
		}
	}()

	messageFile, err := os.OpenFile(resultPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return "", digest, fmt.Errorf("create smtp mta message spool file %q: %w", resultPath, err)
	}

	// Hash the canonical spool written for verification. The hash of the copy a
	// client can retrieve is derived later, after the Authentication-Results
	// prefix is known, by digestFileWithPrefix.
	contentHash := sha256.New()
	sink := io.MultiWriter(messageFile, contentHash)
	trimmedHeaders := bytes.TrimRight(headers, "\r\n")
	_, err = sink.Write(trimmedHeaders)
	if err == nil {
		_, err = io.WriteString(sink, "\r\n\r\n")
	}
	if err == nil {
		_, err = io.Copy(sink, bodyFile)
	}
	if err == nil {
		if syncErr := messageFile.Sync(); syncErr != nil {
			err = fmt.Errorf("sync smtp mta message spool file %q: %w", resultPath, syncErr)
		}
	}
	if closeErr := messageFile.Close(); closeErr != nil && err == nil {
		err = fmt.Errorf("close smtp mta message spool file %q: %w", resultPath, closeErr)
	}
	if err == nil {
		if syncErr := syncDirectoryTree(filepath.Dir(resultPath), cleanRoot); syncErr != nil {
			err = syncErr
		}
	}
	if err != nil {
		os.Remove(resultPath) //nolint:errcheck
		return "", digest, fmt.Errorf("write smtp mta message spool file %q: %w", resultPath, err)
	}

	copy(digest[:], contentHash.Sum(nil))
	return resultPath, digest, nil
}

// copyRawMessageFileToSpool copies sourcePath into the task spool, prepending
// prepend when non-empty. The returned total includes the prefix, so downstream
// size and hash claims describe the bytes this copy actually contains.
func copyRawMessageFileToSpool(spoolRoot, relativePath, sourcePath string, prepend []byte) (resultPath string, total int64, err error) {
	cleanRoot, err := ensureMessageSpoolRoot(spoolRoot)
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
	if err := os.MkdirAll(filepath.Dir(resultPath), 0o750); err != nil {
		return "", 0, fmt.Errorf("create smtp mta message spool directory for %q: %w", resultPath, err)
	}

	sourceFile, err := os.Open(trimmedSourcePath)
	if err != nil {
		return "", 0, fmt.Errorf("open smtp mta source message %q: %w", trimmedSourcePath, err)
	}
	defer func() {
		if closeErr := sourceFile.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close smtp mta source message %q: %w", trimmedSourcePath, closeErr)
		}
	}()

	messageFile, err := os.OpenFile(resultPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return "", 0, fmt.Errorf("create smtp mta message spool file %q: %w", resultPath, err)
	}

	total, copyErr := io.Copy(messageFile, io.MultiReader(bytes.NewReader(prepend), sourceFile))
	if copyErr == nil {
		if syncErr := messageFile.Sync(); syncErr != nil {
			copyErr = fmt.Errorf("sync smtp mta message spool file %q: %w", resultPath, syncErr)
		}
	}
	if closeErr := messageFile.Close(); closeErr != nil && copyErr == nil {
		copyErr = fmt.Errorf("close smtp mta message spool file %q: %w", resultPath, closeErr)
	}
	if copyErr == nil {
		if syncErr := syncDirectoryTree(filepath.Dir(resultPath), cleanRoot); syncErr != nil {
			copyErr = syncErr
		}
	}
	if copyErr != nil {
		os.Remove(resultPath) //nolint:errcheck
		return "", 0, fmt.Errorf("copy smtp mta message spool file %q: %w", resultPath, copyErr)
	}

	return resultPath, total, nil
}

// digestFileWithPrefix returns the SHA-256 of prefix followed by the contents of
// path. It identifies the emitted message copy, which differs from the canonical
// spool by the prepended Authentication-Results header.
func digestFileWithPrefix(path string, prefix []byte) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	file, err := os.Open(path)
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

func removeSpoolFiles(paths []string) {
	for _, path := range paths {
		trimmedPath := strings.TrimSpace(path)
		if trimmedPath == "" {
			continue
		}
		os.Remove(trimmedPath) //nolint:errcheck
	}
}

func sanitizeSpoolToken(value string) string {
	token := strings.TrimSpace(strings.Trim(value, "<>"))
	token = strings.ReplaceAll(token, "/", "_")
	token = strings.ReplaceAll(token, `\\`, "_")
	return token
}

func syncDirectoryTree(startDir, stopDir string) error {
	currentDir := filepath.Clean(startDir)
	rootDir := filepath.Clean(stopDir)

	for {
		dir, err := os.Open(currentDir)
		if err != nil {
			return fmt.Errorf("open smtp mta spool directory %q: %w", currentDir, err)
		}
		syncErr := dir.Sync()
		closeErr := dir.Close()
		if syncErr != nil {
			return fmt.Errorf("sync smtp mta spool directory %q: %w", currentDir, syncErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close smtp mta spool directory %q: %w", currentDir, closeErr)
		}
		if currentDir == rootDir {
			return nil
		}
		nextDir := filepath.Dir(currentDir)
		if nextDir == currentDir {
			return nil
		}
		currentDir = nextDir
	}
}
