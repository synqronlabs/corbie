/*
 * Copyright 2026 Synqronlabs Private Limited
 * SPDX-License-Identifier: AGPL-3.0-only
 */

/*
 * shim.c is the routing sandbox guest's entry point. It owns the Lua state,
 * loads the trusted prelude, loads a revision's precompiled chunk, runs it,
 * and binds the five host imports.
 *
 * Exports (all called by the host, never by tenant code):
 *
 *   corbie_alloc(n) -> ptr        allocate n bytes of guest memory for the host
 *   corbie_free(ptr)              release memory from corbie_alloc
 *   corbie_compile(src, n) -> i32 compile Lua source to a bytecode chunk; the
 *                             chunk is returned through corbie_result
 *   corbie_init(chunk, n) -> i32  create the interpreter and load a chunk
 *   corbie_invoke(mode) -> i32    run the loaded chunk; mode 0 calls handle,
 *                             mode 1 only checks that the top level defines it
 *   corbie_reset()                clear interpreter state between invocations
 *
 * Imports (module "corbie"):
 *
 *   get(path, n, out, cap) -> len     one generic fact getter
 *   call(op, n, args, m, out, cap) -> len   helpers, set membership, HTTP
 *   log(ptr, n)                       one bounded diagnostic line
 *   fault(ptr, n)                     the message of the error about to trap
 *   result(ptr, n)                    the invocation's encoded output
 *
 * A get or call whose encoded result is longer than cap returns the required
 * length without writing; the guest then calls call("pending", ...) with a
 * larger buffer to take the retained result. A negative return means absent
 * (get) or a host-side failure (call).
 */
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

#include "lauxlib.h"
#include "lua.h"
#include "lualib.h"

#define CORBIE_IMPORT(name) __attribute__((import_module("corbie"), import_name(name)))
#define CORBIE_EXPORT(name) __attribute__((export_name(name)))

CORBIE_IMPORT("get")
int32_t corbie_host_get(const char *path, int32_t path_len, char *out, int32_t cap);
CORBIE_IMPORT("call")
int32_t corbie_host_call(const char *op, int32_t op_len, const char *args, int32_t args_len, char *out, int32_t cap);
CORBIE_IMPORT("log")
void corbie_host_log(const char *line, int32_t len);
CORBIE_IMPORT("fault")
void corbie_host_fault(const char *message, int32_t len);
CORBIE_IMPORT("result")
void corbie_host_result(const char *data, int32_t len);

static const char prelude_source[] = {
#embed "prelude.lua"
};

static lua_State *state = NULL;
static int prelude_ref = LUA_NOREF;
static int chunk_ref = LUA_NOREF;

static char *io_buffer = NULL;
static int32_t io_capacity = 0;

_Noreturn void corbieguest_throw(lua_State *L, int status) {
  const char *message = NULL;
  size_t len = 0;
  switch (status) {
    case LUA_ERRMEM:
      message = "not enough memory";
      break;
    case LUA_ERRERR:
      message = "error in error handling";
      break;
    default:
      if (lua_gettop(L) > 0 && lua_type(L, -1) == LUA_TSTRING) {
        message = lua_tolstring(L, -1, &len);
      } else if (lua_gettop(L) > 0) {
        static char typed[64];
        const char *type_name = lua_typename(L, lua_type(L, -1));
        strcpy(typed, "error object is a ");
        strncat(typed, type_name, sizeof(typed) - strlen(typed) - 7);
        strcat(typed, " value");
        message = typed;
      } else {
        message = "unknown error";
      }
  }
  if (len == 0 && message != NULL) {
    len = strlen(message);
  }
  corbie_host_fault(message, (int32_t)len);
  __builtin_trap();
}

static int panic_handler(lua_State *L) {
  corbieguest_throw(L, LUA_ERRRUN);
}

static void ignore_warning(void *ud, const char *message, int tocont) {
  (void)ud;
  (void)message;
  (void)tocont;
}

static int ensure_io_capacity(lua_State *L, int32_t need) {
  if (need <= io_capacity) {
    return 1;
  }
  int32_t next = io_capacity == 0 ? 16384 : io_capacity;
  while (next < need) {
    next *= 2;
  }
  char *grown = realloc(io_buffer, (size_t)next);
  if (grown == NULL) {
    return luaL_error(L, "not enough memory");
  }
  io_buffer = grown;
  io_capacity = next;
  return 1;
}

/* take_pending fetches a result the host retained because it did not fit. */
static int32_t take_pending(lua_State *L, int32_t need) {
  ensure_io_capacity(L, need);
  return corbie_host_call("pending", 7, NULL, 0, io_buffer, io_capacity);
}

/* H.get(path) -> encoded value string, or nil when the fact is absent. */
static int host_get(lua_State *L) {
  size_t path_len = 0;
  const char *path = luaL_checklstring(L, 1, &path_len);
  ensure_io_capacity(L, 1);
  int32_t n = corbie_host_get(path, (int32_t)path_len, io_buffer, io_capacity);
  if (n < 0) {
    lua_pushnil(L);
    return 1;
  }
  if (n > io_capacity) {
    n = take_pending(L, n);
    if (n < 0) {
      return luaL_error(L, "fact %s is unavailable", path);
    }
  }
  lua_pushlstring(L, io_buffer, (size_t)n);
  return 1;
}

/* H.call(op, args) -> encoded value string. */
static int host_call(lua_State *L) {
  size_t op_len = 0;
  size_t args_len = 0;
  const char *op = luaL_checklstring(L, 1, &op_len);
  const char *args = luaL_checklstring(L, 2, &args_len);
  ensure_io_capacity(L, 1);
  int32_t n = corbie_host_call(op, (int32_t)op_len, args, (int32_t)args_len, io_buffer, io_capacity);
  if (n > io_capacity) {
    n = take_pending(L, n);
  }
  if (n < 0) {
    return luaL_error(L, "host call %s failed", op);
  }
  lua_pushlstring(L, io_buffer, (size_t)n);
  return 1;
}

static int host_log(lua_State *L) {
  size_t len = 0;
  const char *line = luaL_checklstring(L, 1, &len);
  corbie_host_log(line, (int32_t)len);
  return 0;
}

static int host_result(lua_State *L) {
  size_t len = 0;
  const char *data = luaL_checklstring(L, 1, &len);
  corbie_host_result(data, (int32_t)len);
  return 0;
}

/* H.setenv(fn, env) replaces a main chunk's _ENV upvalue. */
static int host_setenv(lua_State *L) {
  luaL_checktype(L, 1, LUA_TFUNCTION);
  luaL_checktype(L, 2, LUA_TTABLE);
  lua_pushvalue(L, 2);
  if (lua_setupvalue(L, 1, 1) == NULL) {
    return luaL_error(L, "chunk has no environment upvalue");
  }
  return 0;
}

static const luaL_Reg host_functions[] = {
    {"get", host_get},     {"call", host_call},     {"log", host_log},
    {"result", host_result}, {"setenv", host_setenv}, {NULL, NULL},
};

static lua_State *new_state(void) {
  lua_State *L = luaL_newstate();
  if (L == NULL) {
    corbie_host_fault("not enough memory", 17);
    __builtin_trap();
  }
  lua_atpanic(L, panic_handler);
  lua_setwarnf(L, ignore_warning, NULL);
  /* The heap is a long-lived prelude plus short-lived per-invocation garbage,
   * which is what generational collection is for: a young collection does
   * not re-mark the prelude. */
  lua_gc(L, LUA_GCGEN, 0, 0);
  luaL_requiref(L, LUA_GNAME, luaopen_base, 1);
  luaL_requiref(L, LUA_STRLIBNAME, luaopen_string, 1);
  luaL_requiref(L, LUA_TABLIBNAME, luaopen_table, 1);
  luaL_requiref(L, LUA_MATHLIBNAME, luaopen_math, 1);
  luaL_requiref(L, LUA_UTF8LIBNAME, luaopen_utf8, 1);
  lua_settop(L, 0);
  return L;
}

CORBIE_EXPORT("corbie_alloc")
void *corbie_alloc(int32_t n) { return malloc((size_t)n); }

CORBIE_EXPORT("corbie_free")
void corbie_free(void *ptr) { free(ptr); }

typedef struct {
  char *data;
  size_t len;
  size_t cap;
} dump_buffer;

/* dump_writer appends to a plain heap buffer: lua_dump requires the function
 * on top of the stack, so a luaL_Buffer (which uses stack slots) cannot be
 * used here. */
static int dump_writer(lua_State *L, const void *p, size_t sz, void *ud) {
  dump_buffer *buffer = (dump_buffer *)ud;
  (void)L;
  if (buffer->len + sz > buffer->cap) {
    size_t next = buffer->cap == 0 ? 4096 : buffer->cap;
    while (next < buffer->len + sz) {
      next *= 2;
    }
    char *grown = realloc(buffer->data, next);
    if (grown == NULL) {
      return 1;
    }
    buffer->data = grown;
    buffer->cap = next;
  }
  memcpy(buffer->data + buffer->len, p, sz);
  buffer->len += sz;
  return 0;
}

/*
 * corbie_compile parses tenant source in text mode and returns the bytecode
 * chunk. Debug information is kept so runtime faults carry source lines; the
 * source text itself is never part of the chunk. A syntax error traps through
 * corbieguest_throw with the parser's "script:<line>: ..." message.
 */
CORBIE_EXPORT("corbie_compile")
int32_t corbie_compile(const char *source, int32_t len) {
  lua_State *L = new_state();
  luaL_loadbufferx(L, source, (size_t)len, "=script", "t");
  dump_buffer buffer = {NULL, 0, 0};
  if (lua_dump(L, dump_writer, &buffer, 0) != 0) {
    corbie_host_fault("not enough memory", 17);
    __builtin_trap();
  }
  corbie_host_result(buffer.data, (int32_t)buffer.len);
  free(buffer.data);
  lua_close(L);
  return 0;
}

/*
 * corbie_init creates the interpreter for one pooled instance: it loads the
 * prelude, which returns the invoke function, and loads the revision's
 * bytecode chunk in binary-only mode. Only bytecode produced by corbie_compile and
 * stored by the control plane reaches this function.
 */
CORBIE_EXPORT("corbie_init")
int32_t corbie_init(const char *chunk, int32_t len) {
  if (state != NULL) {
    return -1;
  }
  lua_State *L = new_state();

  /* The string metatable stays private so tenant code cannot reach the
   * shared string library through getmetatable(""). */
  lua_pushliteral(L, "");
  lua_getmetatable(L, -1);
  lua_pushboolean(L, 0);
  lua_setfield(L, -2, "__metatable");
  lua_pop(L, 2);

  luaL_loadbufferx(L, prelude_source, sizeof(prelude_source), "=prelude", "t");
  luaL_newlib(L, host_functions);
  lua_call(L, 1, 1);
  prelude_ref = luaL_ref(L, LUA_REGISTRYINDEX);

  luaL_loadbufferx(L, chunk, (size_t)len, "=script", "b");
  chunk_ref = luaL_ref(L, LUA_REGISTRYINDEX);
  state = L;
  return 0;
}

CORBIE_EXPORT("corbie_invoke")
int32_t corbie_invoke(int32_t mode) {
  if (state == NULL) {
    return -1;
  }
  lua_State *L = state;
  lua_rawgeti(L, LUA_REGISTRYINDEX, prelude_ref);
  lua_rawgeti(L, LUA_REGISTRYINDEX, chunk_ref);
  lua_pushinteger(L, mode);
  lua_call(L, 2, 0);
  lua_settop(L, 0);
  return 0;
}

/*
 * corbie_reset clears the stack between pooled invocations. It deliberately does
 * not force a collection: Lua's incremental collector already runs as the
 * script allocates, a forced step costs more than a small script, and the host
 * recycles any instance whose linear memory grows past its threshold.
 */
CORBIE_EXPORT("corbie_reset")
void corbie_reset(void) {
  if (state != NULL) {
    lua_settop(state, 0);
  }
}
