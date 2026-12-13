// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package scratchfs opens a service's private scratch tree through an
// *os.Root. A scratch path is composed from validated identifiers, but opening
// it through the root means a mistake or a symlink cannot escape the tree.
package scratchfs

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// Open opens the file at path within root.
func Open(root, path string) (*os.File, error) {
	handle, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open scratch root %q: %w", root, err)
	}
	defer func() { _ = handle.Close() }()
	relative, err := relative(root, path)
	if err != nil {
		return nil, err
	}
	file, err := handle.Open(relative)
	if err != nil {
		return nil, fmt.Errorf("open scratch file %q: %w", path, err)
	}
	return file, nil
}

// OpenFile opens or creates the file at path within root.
func OpenFile(root, path string, flag int, perm fs.FileMode) (*os.File, error) {
	handle, err := os.OpenRoot(root)
	if err != nil {
		return nil, fmt.Errorf("open scratch root %q: %w", root, err)
	}
	defer func() { _ = handle.Close() }()
	relative, err := relative(root, path)
	if err != nil {
		return nil, err
	}
	file, err := handle.OpenFile(relative, flag, perm)
	if err != nil {
		return nil, fmt.Errorf("open scratch file %q: %w", path, err)
	}
	return file, nil
}

// ReadFile reads the file at path within root.
func ReadFile(root, path string) ([]byte, error) {
	file, err := Open(root, path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	if err != nil {
		return nil, fmt.Errorf("read scratch file %q: %w", path, err)
	}
	return data, nil
}

// relative is the path inside root; a path that leaves the tree is refused.
func relative(root, path string) (string, error) {
	if !filepath.IsAbs(path) {
		return filepath.FromSlash(path), nil
	}
	relative, err := filepath.Rel(filepath.Clean(root), filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("resolve scratch file %q: %w", path, err)
	}
	if relative == ".." || (len(relative) > 3 && relative[:3] == ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("scratch file %q is outside the scratch root", path)
	}
	return relative, nil
}
