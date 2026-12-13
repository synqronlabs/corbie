// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package submission

import (
	"fmt"
	"os"
	"path/filepath"
)

// syncDirectoryTree fsyncs each directory from startDir up to stopDir after a
// file is created in it, so the new name survives a crash. It opens the
// directories only to sync them and reads nothing; the gosec G304 exclusion for
// this file covers that directory handle.
func syncDirectoryTree(startDir, stopDir string) error {
	currentDir := filepath.Clean(startDir)
	rootDir := filepath.Clean(stopDir)

	for {
		dir, err := os.Open(currentDir)
		if err != nil {
			return fmt.Errorf("open submission spool directory %q: %w", currentDir, err)
		}
		syncErr := dir.Sync()
		closeErr := dir.Close()
		if syncErr != nil {
			return fmt.Errorf("sync submission spool directory %q: %w", currentDir, syncErr)
		}
		if closeErr != nil {
			return fmt.Errorf("close submission spool directory %q: %w", currentDir, closeErr)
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
