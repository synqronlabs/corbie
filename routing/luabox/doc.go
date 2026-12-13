// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

// Package luabox is the generic sandbox that runs tenant routing scripts: Lua
// 5.4 compiled to WebAssembly and executed in-process by wazero. It has no
// mail knowledge; internal/mailpolicy supplies the facts, helpers, and effect
// semantics through the Host interface.
//
// Isolation is structural rather than a runtime policy. The guest
// (guest/shim.c, guest/prelude.lua, and vendored upstream Lua in guest/lua) is
// built without the os, io, debug, package, and coroutine libraries, links
// only five host imports plus WASI stubs that report ENOSYS, and runs with a
// hard 8 MiB memory cap and a context deadline that closes the instance.
// Every Lua error traps the instance after reporting its message, so a fault
// never leaves a half-unwound interpreter in the pool.
//
// Lifecycle: an Engine compiles the guest once per process and verifies it
// against the committed digest in guest/digest.txt. Engine.Compile turns
// source into a bytecode chunk at publish time, so the DATA path never parses
// Lua. A Program pools warm instances for one revision's chunk; each
// invocation builds a fresh script environment, so no script-visible state
// survives between messages. Instances are destroyed on any fault and
// recycled after a run count or memory threshold.
//
// The guest artifact is a gitignored build output. Run `make luabox-wasm`
// before building a binary that evaluates scripts; NewEngine returns
// ErrGuestUnavailable when it is missing and ErrGuestStale when it does not
// match the committed digest.
package luabox
