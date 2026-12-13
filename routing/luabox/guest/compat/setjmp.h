/*
 * Copyright 2026 Synqronlabs Private Limited
 * SPDX-License-Identifier: AGPL-3.0-only
 */

/*
 * compat/setjmp.h shadows the libc header for the sandbox guest. Upstream
 * ldo.c includes <setjmp.h> unconditionally, but corbie_lua_user.h replaces
 * LUAI_THROW/LUAI_TRY with a trap, so no setjmp/longjmp symbol is used and the
 * wasm exception-handling proposal is not required.
 */
#ifndef CORBIE_COMPAT_SETJMP_H
#define CORBIE_COMPAT_SETJMP_H
#endif
