/*
 * compat/setjmp.h shadows the libc header for the sandbox guest. Upstream
 * ldo.c includes <setjmp.h> unconditionally, but mxlua_user.h replaces
 * LUAI_THROW/LUAI_TRY with a trap, so no setjmp/longjmp symbol is used and the
 * wasm exception-handling proposal is not required.
 */
#ifndef MXLUA_COMPAT_SETJMP_H
#define MXLUA_COMPAT_SETJMP_H
#endif
