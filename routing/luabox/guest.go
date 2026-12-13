// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package luabox

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
)

// guestFiles embeds the built guest. The dist directory always holds a
// tracked .gitkeep so the package compiles on a fresh checkout; the artifact
// itself is a gitignored build output of `make luabox-wasm`.
//
//go:embed all:guest/dist
var guestFiles embed.FS

// committedDigest is the reviewed SHA-256 of the guest artifact.
//
//go:embed guest/digest.txt
var committedDigest string

const guestPath = "guest/dist/luabox.guest.wasm"

// GuestWASM returns the embedded guest artifact, for serving the same module
// to the dashboard simulator.
func GuestWASM() ([]byte, error) {
	return guestBytes()
}

func guestBytes() ([]byte, error) {
	wasm, err := guestFiles.ReadFile(guestPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrGuestUnavailable
	}
	if err != nil {
		return nil, fmt.Errorf("read luabox guest: %w", err)
	}
	return wasm, nil
}
