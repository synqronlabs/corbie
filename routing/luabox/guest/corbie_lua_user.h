/*
 * Copyright 2026 Synqronlabs Private Limited
 * SPDX-License-Identifier: AGPL-3.0-only
 */

/*
 * corbie_lua_user.h is included at the end of lua.h through LUA_USER_H. It adapts
 * the unmodified upstream Lua 5.4 sources to the routing sandbox without
 * patching them.
 *
 * Error handling. Upstream Lua unwinds errors with setjmp/longjmp, which a
 * wasm guest can only implement with the exception-handling proposal or a
 * host-side stack snapshot. Neither is portable between wazero and the
 * dashboard's browser runtime, so the sandbox has no catchable errors: every
 * Lua error reports its message to the host through corbie_host_fault and then traps.
 * The host treats a trap as a script fault and discards the instance, so no
 * half-unwound interpreter state is ever reused. pcall and xpcall are removed
 * from the script environment for the same reason.
 *
 * Determinism. The string-hash seed and the table.sort pivot seed are
 * constants instead of values derived from the wall clock and a heap address,
 * so a script observes the same iteration and sort order on every run.
 */
#ifndef CORBIE_LUA_USER_H
#define CORBIE_LUA_USER_H

#define LUAI_THROW(L, c) corbieguest_throw((L), (c)->status)
#define LUAI_TRY(L, c, a) \
  {                       \
    a                     \
  }
#define luai_jmpbuf int

#define luai_makeseed(L) ((unsigned int)0x6d787276u)

/* Hooks are unavailable (no debug library), so the trap field needs no
 * async-signal type; wasm has no signals. */
#define l_signalT int

/* table.sort uses a fixed pivot seed instead of clock() and time(). */
#define l_randomizePivot() 0u

_Noreturn void corbieguest_throw(lua_State *L, int status);

#endif
