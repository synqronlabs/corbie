// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package mta

import (
	"crypto/sha256"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	ravenserver "github.com/synqronlabs/raven/server"
)

// The shared spool is only ever mounted by mail-path pods that share GID 65534,
// so spool files stay group-readable for that identity and unreadable to every
// other principal.
func TestSpoolStorageRestrictsFileAndDirectoryPermissions(t *testing.T) {
	spoolRoot := filepath.Join(t.TempDir(), "spool")

	bodyPath, _, _, err := streamBodyToSpool(spoolRoot, "tenants/t/listeners/l/2026/05/02/session/body.tmp", strings.NewReader("body"))
	require.NoError(t, err)
	assertRestrictedSpoolFile(t, bodyPath)

	require.NoError(t, os.MkdirAll(spoolRoot, 0o700))
	sourcePath := filepath.Join(spoolRoot, "source.eml")
	require.NoError(t, os.WriteFile(sourcePath, []byte("From: a@example.test\r\n\r\nbody\r\n"), 0o600))

	copiedPath, _, err := copyRawMessageFileToSpool(spoolRoot, "tenants/t/listeners/l/2026/05/02/session/copied.eml", sourcePath, nil)
	require.NoError(t, err)
	assertRestrictedSpoolFile(t, copiedPath)

	rawPath, digest, err := writeRawMessageToSpool(
		spoolRoot,
		"tenants/t/listeners/l/2026/05/02/session/message.eml",
		ravenserver.MessageHeaders("Subject: test\r\nFrom: a@example.test\r\n"),
		sourcePath,
	)
	require.NoError(t, err)
	assertRestrictedSpoolFile(t, rawPath)

	raw, err := os.ReadFile(rawPath)
	require.NoError(t, err)
	assert.Equal(t, sha256.Sum256(raw), digest, "spool digest must identify the written bytes")

	rootInfo, err := os.Stat(spoolRoot)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), rootInfo.Mode().Perm(), "spool root")
}

func TestCopyRawMessageFileToSpoolPrependsHeaders(t *testing.T) {
	spoolRoot := filepath.Join(t.TempDir(), "spool")
	require.NoError(t, os.MkdirAll(spoolRoot, 0o700))
	sourcePath := filepath.Join(spoolRoot, "source.eml")
	message := []byte("Received: from client\r\n\r\nbody\r\n")
	require.NoError(t, os.WriteFile(sourcePath, message, 0o600))
	prefix := "Authentication-Results: mx.example.test; spf=pass\r\n"

	copiedPath, total, err := copyRawMessageFileToSpool(
		spoolRoot,
		"tenants/t/listeners/l/2026/05/02/session/copied.eml",
		sourcePath,
		[]byte(prefix),
	)
	require.NoError(t, err)
	assert.Equal(t, int64(len(prefix)+len(message)), total)

	copied, err := os.ReadFile(copiedPath)
	require.NoError(t, err)
	assert.Equal(t, append([]byte(prefix), message...), copied)

	digest, err := digestFileWithPrefix(spoolRoot, sourcePath, []byte(prefix))
	require.NoError(t, err)
	assert.Equal(t, sha256.Sum256(copied), digest, "prefixed digest must identify the emitted copy")
}

func assertRestrictedSpoolFile(t *testing.T, path string) {
	t.Helper()

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "file %s", path)

	dirInfo, err := os.Stat(filepath.Dir(path))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm(), "directory for %s", path)
}
