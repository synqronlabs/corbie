// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"uuid"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEnsureMessageSpoolRootCreatesDirectory(t *testing.T) {
	rootPath := filepath.Join(t.TempDir(), "spool")

	resolved, err := ensureScratchRoot(rootPath)
	require.NoError(t, err)

	assert.Equal(t, rootPath, resolved)
	assert.DirExists(t, rootPath)
}

func TestWriteRenderedMessageFromFileCreatesFinalSpoolFile(t *testing.T) {
	spoolRoot := t.TempDir()
	headerBlock := []byte("Subject: spool test\r\nFrom: sender@example.test\r\n")
	bodyContent := []byte("hello from Corbie\r\n")

	bodyPath, _, _, err := streamBodyToSpool(spoolRoot, "tenants/test/body.tmp", strings.NewReader(string(bodyContent)))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, os.Remove(bodyPath)) })

	finalPath, totalBytes, err := writeRenderedMessageFromFile(spoolRoot, "tenants/test/listeners/test/2026/05/02/submission/task.eml", headerBlock, bodyPath)
	require.NoError(t, err)

	rendered, err := os.ReadFile(finalPath)
	require.NoError(t, err)

	want := append(append(headerBlock, []byte("\r\n")...), bodyContent...)
	assert.Equal(t, string(want), string(rendered))
	assert.EqualValues(t, len(want), totalBytes)
	assert.FileExists(t, finalPath)
}

func TestMessageSpoolRelativePathIsUniqueAcrossSubmissionRetries(t *testing.T) {
	tenantID := uuid.New()
	listenerID := uuid.New()
	acceptedAt := time.Date(2026, time.September, 12, 10, 0, 0, 0, time.UTC)

	first := messageScratchRelativePath(tenantID, listenerID, "<client@example.test>", "<client@example.test>", acceptedAt)
	second := messageScratchRelativePath(tenantID, listenerID, "<client@example.test>", "<client@example.test>", acceptedAt)

	assert.NotEqual(t, first, second)
	assert.Contains(t, first, "client@example.test")
	assert.Contains(t, second, "client@example.test")
}

// The shared spool is only ever mounted by mail-path pods that share GID 65534,
// so spool files stay group-readable for that identity and unreadable to every
// other principal.
func TestSpoolStorageRestrictsFileAndDirectoryPermissions(t *testing.T) {
	spoolRoot := filepath.Join(t.TempDir(), "spool")

	bodyPath, _, _, err := streamBodyToSpool(spoolRoot, "tenants/test/body.tmp", strings.NewReader("body"))
	require.NoError(t, err)
	assertRestrictedSpoolFile(t, bodyPath)

	finalPath, _, err := writeRenderedMessageFromFile(
		spoolRoot,
		"tenants/test/listeners/test/2026/05/02/submission/task.eml",
		[]byte("Subject: spool test\r\nFrom: sender@example.test\r\n"),
		bodyPath,
	)
	require.NoError(t, err)
	assertRestrictedSpoolFile(t, finalPath)

	rootInfo, err := os.Stat(spoolRoot)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), rootInfo.Mode().Perm(), "spool root")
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
