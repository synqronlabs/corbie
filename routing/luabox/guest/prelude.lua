-- Copyright 2026 Synqronlabs Private Limited
-- SPDX-License-Identifier: AGPL-3.0-only

-- prelude.lua is the trusted half of the routing sandbox guest. shim.c loads
-- it once per pooled instance with the host function table and keeps the
-- returned invoke function. Tenant code never sees this chunk's locals.
--
-- Responsibilities:
--   * build a fresh, strict environment for every invocation (no state
--     survives between messages);
--   * expose `mail` as a lazily loaded, read-only view over the host getter;
--   * expose `corbie` as staged effects plus pure helpers, with client-side
--     argument checks (the host re-validates everything);
--   * serialize the staged intents into one buffer for the host.
--
-- Values cross the boundary in one tagged binary encoding, written and read
-- with string.pack: z nil, f false, t true, i int64, d float64, s string
-- (u32 length), a array (u32 count), m map (u32 count, key/value pairs), and
-- e host error (u32 length message, host to guest only).

local H = ...

local error, type, tostring, select = error, type, tostring, select
local next, rawget, rawset, rawlen = next, rawget, rawset, rawlen
local setmetatable, ipairs, math_type = setmetatable, ipairs, math.type
local spack, sunpack, slower, sformat = string.pack, string.unpack, string.lower, string.format
local tconcat = table.concat

local MAX_DEPTH = 32
local MAX_HEADER_OPS = 16
local MAX_NON_TERMINAL = 8

-- Read-only views remember their backing table so encode can see through them.
local raw_of = setmetatable({}, { __mode = "k" })

---------------------------------------------------------------------------
-- Encoding
---------------------------------------------------------------------------

local encode_into

local function is_array(t, n)
  if n == 0 then
    return false
  end
  local count = 0
  for _ in next, t do
    count = count + 1
    if count > n then
      return false
    end
  end
  return count == n
end

encode_into = function(out, v, depth)
  local tv = type(v)
  if v == nil then
    out[#out + 1] = "z"
  elseif tv == "boolean" then
    out[#out + 1] = v and "t" or "f"
  elseif tv == "number" then
    if math_type(v) == "integer" then
      out[#out + 1] = spack("<c1i8", "i", v)
    else
      out[#out + 1] = spack("<c1d", "d", v)
    end
  elseif tv == "string" then
    out[#out + 1] = spack("<c1s4", "s", v)
  elseif tv == "table" then
    if depth >= MAX_DEPTH then
      error("value is nested too deeply (limit " .. MAX_DEPTH .. ")", 0)
    end
    local t = raw_of[v] or v
    local n = rawlen(t)
    if is_array(t, n) then
      out[#out + 1] = spack("<c1I4", "a", n)
      for i = 1, n do
        encode_into(out, rawget(t, i), depth + 1)
      end
    else
      local keys = {}
      for k in next, t do
        local tk = type(k)
        if tk == "number" then
          keys[#keys + 1] = k
        elseif tk == "string" then
          keys[#keys + 1] = k
        else
          error("table keys must be strings or numbers, got " .. tk, 0)
        end
      end
      out[#out + 1] = spack("<c1I4", "m", #keys)
      for _, k in ipairs(keys) do
        out[#out + 1] = spack("<c1s4", "s", tostring(k))
        encode_into(out, rawget(t, k), depth + 1)
      end
    end
  else
    error("cannot encode a " .. tv .. " value", 0)
  end
end

local function encode(v)
  local out = {}
  encode_into(out, v, 0)
  return tconcat(out)
end

local function decode_at(s, pos)
  local tag = s:sub(pos, pos)
  pos = pos + 1
  if tag == "z" then
    return nil, pos
  elseif tag == "t" then
    return true, pos
  elseif tag == "f" then
    return false, pos
  elseif tag == "i" then
    return sunpack("<i8", s, pos)
  elseif tag == "d" then
    return sunpack("<d", s, pos)
  elseif tag == "s" then
    return sunpack("<s4", s, pos)
  elseif tag == "a" then
    local n
    n, pos = sunpack("<I4", s, pos)
    local t = {}
    for i = 1, n do
      t[i], pos = decode_at(s, pos)
    end
    return t, pos
  elseif tag == "m" then
    local n
    n, pos = sunpack("<I4", s, pos)
    local t = {}
    for _ = 1, n do
      local k, v
      k, pos = decode_at(s, pos)
      v, pos = decode_at(s, pos)
      t[k] = v
    end
    return t, pos
  elseif tag == "e" then
    local message = sunpack("<s4", s, pos)
    error(message, 0)
  end
  error("malformed host value (tag " .. tostring(tag) .. ")", 0)
end

local function decode(s)
  local v = decode_at(s, 1)
  return v
end

---------------------------------------------------------------------------
-- Read-only views
---------------------------------------------------------------------------

local function read_only_error()
  error("mail facts are read-only", 2)
end

local function view_len(view)
  return #raw_of[view]
end

local function view_pairs(view)
  return next, raw_of[view], nil
end

local write_errors = {}

local function write_error_for(message)
  local on_write = write_errors[message]
  if on_write == nil then
    on_write = function()
      error(message, 2)
    end
    write_errors[message] = on_write
  end
  return on_write
end

-- freeze returns a read-only view of t (recursively). message names what is
-- read-only in the error a write raises. Metamethods are shared; only the
-- __index link is per view.
local function freeze(t, message)
  if type(t) ~= "table" then
    return t
  end
  for k, v in next, t do
    if type(v) == "table" then
      t[k] = freeze(v, message)
    end
  end
  local view = setmetatable({}, {
    __index = t,
    __newindex = message and write_error_for(message) or read_only_error,
    __len = view_len,
    __pairs = view_pairs,
    __metatable = false,
  })
  raw_of[view] = t
  return view
end

---------------------------------------------------------------------------
-- Host calls
---------------------------------------------------------------------------

-- call raises host-side validation failures at the tenant's call site. The
-- effect wrappers that use it must not tail-call it: a tail call removes the
-- wrapper's frame and the error level would point past the tenant's code.
local function call(level, op, ...)
  local args = { ... }
  for i = 1, select("#", ...) do
    if args[i] == nil then
      args[i] = false
    end
  end
  local encoded = H.call(op, encode(args))
  if encoded:sub(1, 1) == "e" then
    error((sunpack("<s4", encoded, 2)), level + 1)
  end
  return (decode(encoded))
end

---------------------------------------------------------------------------
-- mail
---------------------------------------------------------------------------

local GROUPS = {
  schema = true,
  listener = true,
  tenant = true,
  message = true,
  envelope = true,
  route = true,
  sender = true,
  from = true,
  auth = true,
  verdicts = true,
  session = true,
  received_at = true,
}

local function dkim_covers(self, name)
  if type(name) ~= "string" then
    error("mail.auth.dkim:covers expects a header name", 2)
  end
  local wanted = slower(name)
  local results = self.results
  if results == nil then
    return false
  end
  for _, result in ipairs(results) do
    if result.status == "pass" and result.signed_headers ~= nil then
      for _, header in ipairs(result.signed_headers) do
        if slower(header) == wanted then
          return true
        end
      end
    end
  end
  return false
end

local function build_headers()
  local encoded = H.get("headers")
  local list = encoded and decode(encoded) or {}
  local index, names = {}, {}
  for _, pair in ipairs(list) do
    local key = slower(pair[1])
    local values = index[key]
    if values == nil then
      values = {}
      index[key] = values
      names[#names + 1] = key
    end
    values[#values + 1] = pair[2]
  end
  local headers = {}
  local function check(self, name, method)
    if raw_of[self] ~= headers then
      error("use mail.headers:" .. method .. "(name) with a colon", 3)
    end
    if type(name) ~= "string" then
      error("mail.headers:" .. method .. " expects a header name", 3)
    end
    return index[slower(name)]
  end
  function headers.get(self, name)
    local values = check(self, name, "get")
    return values and values[1]
  end
  function headers.all(self, name)
    local values = check(self, name, "all") or {}
    local copy = {}
    for i, v in ipairs(values) do
      copy[i] = v
    end
    return copy
  end
  function headers.count(self, name)
    local values = check(self, name, "count")
    return values and #values or 0
  end
  function headers.names(self)
    if raw_of[self] ~= headers then
      error("use mail.headers:names() with a colon", 2)
    end
    local copy = {}
    for i, v in ipairs(names) do
      copy[i] = v
    end
    return copy
  end
  return freeze(headers)
end

local function build_body()
  local body = {}
  function body.text(self, max_bytes)
    if self ~= body and raw_of[self] ~= body then
      error("use mail.body:text(max_bytes) with a colon", 2)
    end
    if math_type(max_bytes) ~= "integer" or max_bytes < 1 or max_bytes > 65536 then
      error("mail.body:text expects an integer max_bytes between 1 and 65536", 2)
    end
    local encoded = H.get("body.text:" .. max_bytes)
    if encoded == nil then
      return nil
    end
    local value = decode(encoded)
    return value.text, value.truncated
  end
  -- Attachments and links come from one bounded walk of the message, made on
  -- first use; repeated calls in one invocation reuse the decoded result.
  local cache = {}
  local function content(self, method, path)
    if self ~= body and raw_of[self] ~= body then
      error("use mail.body:" .. method .. "() with a colon", 3)
    end
    local value = cache[path]
    if value == nil then
      local encoded = H.get(path)
      if encoded == nil then
        return nil
      end
      value = freeze(decode(encoded))
      cache[path] = value
    end
    return value
  end
  -- Not tail calls: content raises at level 3, the tenant's call site.
  -- Returns the list, whether it was truncated, and the count of attachment parts.
  function body.attachments(self)
    local value = content(self, "attachments", "body.attachments")
    if value == nil then
      return nil
    end
    return value.items, value.truncated, value.count
  end
  function body.links(self)
    local value = content(self, "links", "body.links")
    return value
  end
  return freeze(body)
end

local function build_mail()
  local cache = {}
  return setmetatable({}, {
    __index = function(_, key)
      local value = cache[key]
      if value ~= nil then
        return value
      end
      if key == "headers" then
        value = build_headers()
      elseif key == "body" then
        value = build_body()
      elseif GROUPS[key] then
        local encoded = H.get(key)
        if encoded == nil then
          return nil
        end
        value = decode(encoded)
        if key == "auth" and type(value) == "table" and type(value.dkim) == "table" then
          value.dkim.covers = dkim_covers
        end
        value = freeze(value)
      else
        error("mail has no field '" .. tostring(key) .. "'", 2)
      end
      cache[key] = value
      return value
    end,
    __newindex = read_only_error,
    __metatable = false,
  })
end

-- encode_check reports whether a value is encodable without raising, so
-- json:encode can name the problem at the tenant's call site.
local function encode_check(value)
  local depth_error
  local function walk(v, depth)
    local tv = type(v)
    if tv == "table" then
      if depth >= MAX_DEPTH then
        depth_error = "value is nested too deeply (limit " .. MAX_DEPTH .. ")"
        return false
      end
      local t = raw_of[v] or v
      for k, child in next, t do
        local tk = type(k)
        if tk ~= "string" and tk ~= "number" then
          depth_error = "table keys must be strings or numbers, got " .. tk
          return false
        end
        if not walk(child, depth + 1) then
          return false
        end
      end
      return true
    end
    if tv == "function" or tv == "userdata" or tv == "thread" then
      depth_error = "cannot encode a " .. tv .. " value"
      return false
    end
    return true
  end
  if walk(value, 0) then
    return true
  end
  return false, depth_error
end

---------------------------------------------------------------------------
-- corbie
---------------------------------------------------------------------------

local function check_options(opts, name, spec, level)
  level = (level or 2) + 1
  if opts == nil then
    opts = {}
  end
  if type(opts) ~= "table" then
    error(name .. " expects a table of options", level)
  end
  for key, value in next, opts do
    local want = spec[key]
    if want == nil then
      error(name .. " has no option '" .. tostring(key) .. "'", level)
    end
    local got = type(value)
    if want == "integer" then
      if math_type(value) ~= "integer" then
        error(name .. " option '" .. key .. "' must be an integer", level)
      end
    elseif want == "string|table" then
      if got ~= "string" and got ~= "table" then
        error(name .. " option '" .. key .. "' must be a string", level)
      end
    elseif got ~= want then
      error(name .. " option '" .. key .. "' must be a " .. want, level)
    end
  end
  return opts
end

local function require_string(value, what, level)
  if type(value) == "number" then
    return tostring(value)
  end
  if type(value) ~= "string" then
    error(what .. " must be a string", level + 1)
  end
  return value
end

-- build_corbie creates the corbie surface once per pooled instance. Per-invocation
-- state lives in `state` (the listener type and the staging buffer), which
-- invoke replaces before every run, so no closure is rebuilt per message and
-- no staged intent survives into the next invocation.
local function build_corbie(state)
  local corbie = {}

  local function only(name, listener_type, level)
    if state.listener_type ~= listener_type then
      error(name .. " is not available on " .. tostring(state.listener_type) .. " listeners", level + 1)
    end
  end

  local function stage_non_terminal(intent, level)
    if state.stage.non_terminal >= MAX_NON_TERMINAL then
      error("too many non-terminal effects (limit " .. MAX_NON_TERMINAL .. ")", level + 1)
    end
    state.stage.non_terminal = state.stage.non_terminal + 1
    state.stage.intents[#state.stage.intents + 1] = intent
  end

  local function stage_terminal(intent, level)
    if state.stage.terminal ~= nil then
      error(
        "a terminal effect was already staged (" .. state.stage.terminal.kind .. "); only one terminal effect is allowed",
        level + 1
      )
    end
    state.stage.terminal = intent
  end

  local function method_receiver(self, object, name, level)
    if self ~= object and raw_of[self] ~= object then
      error("use " .. name .. " with a colon", level + 1)
    end
  end

  -- Header effects.
  local header = {}
  local function header_op(op, name, value, level)
    if state.stage.header_ops >= MAX_HEADER_OPS then
      error("too many header operations (limit " .. MAX_HEADER_OPS .. ")", level + 1)
    end
    state.stage.header_ops = state.stage.header_ops + 1
    state.stage.intents[#state.stage.intents + 1] = { kind = "header." .. op, name = name, value = value }
  end
  function header.set(self, name, value)
    method_receiver(self, header, "corbie.header:set(name, value)", 2)
    header_op("set", require_string(name, "header name", 2), require_string(value, "header value", 2), 2)
  end
  function header.append(self, name, value)
    method_receiver(self, header, "corbie.header:append(name, value)", 2)
    header_op("append", require_string(name, "header name", 2), require_string(value, "header value", 2), 2)
  end
  function header.remove(self, name)
    method_receiver(self, header, "corbie.header:remove(name)", 2)
    header_op("remove", require_string(name, "header name", 2), nil, 2)
  end
  corbie.header = header

  local recipients = {}
  function recipients.add(self, address)
    method_receiver(self, recipients, "corbie.recipients:add(address)", 2)
    only("corbie.recipients:add", "submission", 2)
    stage_non_terminal({ kind = "recipients.add", address = require_string(address, "recipient address", 2) }, 2)
  end
  corbie.recipients = recipients

  local archive = {}
  function archive.s3(self, opts)
    method_receiver(self, archive, "corbie.archive:s3{...}", 2)
    only("corbie.archive:s3", "mta", 2)
    opts = check_options(opts, "corbie.archive:s3", { ref = "string", key = "string" })
    stage_non_terminal({ kind = "archive.s3", ref = opts.ref, key = opts.key }, 2)
  end
  corbie.archive = archive

  local forward = {}
  function forward.smtp(self, opts)
    method_receiver(self, forward, "corbie.forward:smtp{...}", 2)
    only("corbie.forward:smtp", "mta", 2)
    opts = check_options(opts, "corbie.forward:smtp", { ref = "string" })
    stage_non_terminal({ kind = "forward.smtp", ref = opts.ref }, 2)
  end
  corbie.forward = forward

  -- Terminal effects.
  local deliver = {}
  function deliver.shared(self)
    method_receiver(self, deliver, "corbie.deliver:shared()", 2)
    only("corbie.deliver:shared", "submission", 2)
    stage_terminal({ kind = "deliver.shared" }, 2)
  end
  function deliver.dedicated(self, opts)
    method_receiver(self, deliver, "corbie.deliver:dedicated{...}", 2)
    only("corbie.deliver:dedicated", "submission", 2)
    opts = check_options(opts, "corbie.deliver:dedicated", { pool = "string" })
    stage_terminal({ kind = "deliver.dedicated", pool = opts.pool }, 2)
  end
  function deliver.smarthost(self, opts)
    method_receiver(self, deliver, "corbie.deliver:smarthost{...}", 2)
    only("corbie.deliver:smarthost", "submission", 2)
    opts = check_options(opts, "corbie.deliver:smarthost", { ref = "string", pool = "string" })
    stage_terminal({ kind = "deliver.smarthost", ref = opts.ref, pool = opts.pool }, 2)
  end
  corbie.deliver = deliver

  local relay = {}
  function relay.smtp(self, opts)
    method_receiver(self, relay, "corbie.relay:smtp{...}", 2)
    only("corbie.relay:smtp", "mta", 2)
    opts = check_options(opts, "corbie.relay:smtp", { ref = "string", pool = "string" })
    stage_terminal({ kind = "relay.smtp", ref = opts.ref, pool = opts.pool }, 2)
  end
  corbie.relay = relay

  function corbie.reply(opts)
    only("corbie.reply", "mta", 2)
    opts = check_options(opts, "corbie.reply", { template = "string" })
    stage_terminal({ kind = "reply", template = opts.template }, 2)
  end

  function corbie.drop(opts)
    opts = check_options(opts, "corbie.drop", { reason = "string" })
    stage_terminal({ kind = "drop", reason = opts.reason }, 2)
  end

  local response_spec = { code = "integer", enhanced = "string", text = "string", reason = "string" }
  function corbie.reject(opts)
    opts = check_options(opts, "corbie.reject", response_spec)
    stage_terminal(
      { kind = "reject", code = opts.code, enhanced = opts.enhanced, text = opts.text, reason = opts.reason },
      2
    )
  end
  function corbie.defer(opts)
    opts = check_options(opts, "corbie.defer", response_spec)
    stage_terminal(
      { kind = "defer", code = opts.code, enhanced = opts.enhanced, text = opts.text, reason = opts.reason },
      2
    )
  end

  -- Request/response and helpers.
  function corbie.http(opts)
    opts = check_options(opts, "corbie.http", {
      ref = "string",
      method = "string",
      headers = "table",
      query = "table",
      body = "string",
      timeout_ms = "integer",
    })
    local ok, problem = encode_check(opts)
    if not ok then
      error("corbie.http: " .. problem, 2)
    end
    local result = call(2, "http", opts)
    return result
  end

  local sets = {}
  function sets.contains(self, ref, address)
    method_receiver(self, sets, "corbie.sets:contains(ref, address)", 2)
    local result = call(2, "sets.contains", require_string(ref, "set name", 2), require_string(address, "address", 2))
    return result
  end
  function sets.any(self, ref, addresses)
    method_receiver(self, sets, "corbie.sets:any(ref, addresses)", 2)
    if type(addresses) ~= "table" then
      error("corbie.sets:any expects an array of addresses", 2)
    end
    local result = call(2, "sets.any", require_string(ref, "set name", 2), addresses)
    return result
  end
  corbie.sets = sets

  local cidr = {}
  function cidr.contains(self, address, prefix)
    method_receiver(self, cidr, "corbie.cidr:contains(address, cidr)", 2)
    local result = call(2, "cidr.contains", require_string(address, "address", 2), require_string(prefix, "cidr", 2))
    return result
  end
  corbie.cidr = cidr

  local addr = {}
  function addr.domain(self, value)
    method_receiver(self, addr, "corbie.addr:domain(address)", 2)
    local result = call(2, "addr.domain", require_string(value, "address", 2))
    return result
  end
  addr["local"] = function(self, value)
    method_receiver(self, addr, "corbie.addr:local(address)", 2)
    local result = call(2, "addr.local", require_string(value, "address", 2))
    return result
  end
  function addr.normalize(self, value)
    method_receiver(self, addr, "corbie.addr:normalize(address)", 2)
    local result = call(2, "addr.normalize", require_string(value, "address", 2))
    return result
  end
  corbie.addr = addr

  local text = {}
  function text.slugify(self, value)
    method_receiver(self, text, "corbie.text:slugify(text)", 2)
    local result = call(2, "text.slugify", require_string(value, "text", 2))
    return result
  end
  function text.matches(self, value, pattern)
    method_receiver(self, text, "corbie.text:matches(text, pattern)", 2)
    local result = call(2, "text.matches", require_string(value, "text", 2), require_string(pattern, "pattern", 2))
    return result
  end
  corbie.text = text

  local hash = {}
  function hash.sha256_hex(self, value)
    method_receiver(self, hash, "corbie.hash:sha256_hex(text)", 2)
    local result = call(2, "hash.sha256_hex", require_string(value, "text", 2))
    return result
  end
  corbie.hash = hash

  local json = {}
  function json.encode(self, value)
    method_receiver(self, json, "corbie.json:encode(value)", 2)
    local ok, problem = encode_check(value)
    if not ok then
      error("corbie.json:encode: " .. problem, 2)
    end
    local result = call(2, "json.encode", value)
    return result
  end
  function json.decode(self, value)
    method_receiver(self, json, "corbie.json:decode(text)", 2)
    local result = call(2, "json.decode", require_string(value, "json text", 2))
    if result[1] then
      return result[2]
    end
    return nil, result[2]
  end
  corbie.json = json

  function corbie.log(message)
    local tm = type(message)
    if tm == "table" then
      error("corbie.log accepts strings; use corbie.json:encode to log a table", 2)
    elseif tm ~= "string" then
      message = tostring(message)
    end
    H.log(message)
  end

  for key, value in next, corbie do
    if type(value) == "table" then
      corbie[key] = freeze(value, "corbie is read-only")
    end
  end
  return setmetatable({}, {
    __index = function(_, key)
      local value = corbie[key]
      if value == nil then
        error("corbie has no member '" .. tostring(key) .. "'", 2)
      end
      return value
    end,
    __newindex = function()
      error("corbie is read-only", 2)
    end,
    __metatable = false,
  })
end

---------------------------------------------------------------------------
-- Environment
---------------------------------------------------------------------------

local SAFE_BASE = {
  "assert",
  "error",
  "getmetatable",
  "ipairs",
  "next",
  "pairs",
  "rawequal",
  "rawget",
  "rawlen",
  "rawset",
  "select",
  "setmetatable",
  "tonumber",
  "tostring",
  "type",
  "_VERSION",
}

local base_functions = {}
for _, name in ipairs(SAFE_BASE) do
  base_functions[name] = _G[name]
end

local function copy(t)
  local c = {}
  for k, v in next, t do
    c[k] = v
  end
  return c
end

-- Library views are built once per instance and shared read-only across
-- invocations, so a script cannot stash state in string, math, table, or utf8.
local library_string = copy(string)
library_string.dump = nil
local library_math = copy(math)
library_math.random = nil
library_math.randomseed = nil
local libraries = {
  string = freeze(library_string, "the string library is read-only"),
  math = freeze(library_math, "the math library is read-only"),
  table = freeze(copy(table), "the table library is read-only"),
  utf8 = freeze(copy(utf8), "the utf8 library is read-only"),
}

-- allow_handle is true only while the chunk's top level runs, so the single
-- permitted global (handle) cannot be reassigned from inside handle.
local allow_handle = false

-- globals is the shared, read-only global namespace. Every invocation gets a
-- fresh, empty environment table that falls back to it, so per-invocation
-- setup costs one table rather than a copy of every global.
local globals = copy(base_functions)
for name, library in next, libraries do
  globals[name] = library
end

local env_metatable = {
  __index = function(env, key)
    local value = globals[key]
    if value ~= nil then
      return value
    end
    if key == "_G" then
      return env
    end
    error("undefined global '" .. tostring(key) .. "'", 2)
  end,
  __newindex = function(t, key, value)
    if allow_handle and key == "handle" then
      rawset(t, key, value)
      return
    end
    error("assignment to global '" .. tostring(key) .. "'; declare it with local", 2)
  end,
  __metatable = false,
}

local function new_env()
  return setmetatable({}, env_metatable)
end

---------------------------------------------------------------------------
-- Invocation
---------------------------------------------------------------------------

local MODE_HANDLE = 0

local state = { listener_type = nil, stage = nil }
local corbie_surface = build_corbie(state)

return function(chunk, mode)
  local env = new_env()
  H.setenv(chunk, env)
  allow_handle = true
  chunk()
  allow_handle = false

  local handle = rawget(env, "handle")
  if type(handle) ~= "function" then
    error("script must define function handle(mail, corbie)", 0)
  end
  if mode ~= MODE_HANDLE then
    H.result(encode({ ok = true }))
    return
  end

  local listener_encoded = H.get("listener")
  local listener = listener_encoded and decode(listener_encoded) or {}
  local stage = { intents = {}, header_ops = 0, non_terminal = 0, terminal = nil }
  state.listener_type = listener.type
  state.stage = stage
  handle(build_mail(), corbie_surface)
  state.stage = nil
  H.result(encode({ intents = stage.intents, terminal = stage.terminal }))
end
