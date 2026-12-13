// Copyright 2026 Synqronlabs Private Limited
// SPDX-License-Identifier: AGPL-3.0-only

package luabox

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
)

// Value tags of the guest/host encoding. The prelude in guest/prelude.lua
// writes and reads the same format with string.pack.
const (
	tagNil    = 'z'
	tagFalse  = 'f'
	tagTrue   = 't'
	tagInt    = 'i'
	tagFloat  = 'd'
	tagString = 's'
	tagArray  = 'a'
	tagMap    = 'm'
	tagError  = 'e'
)

// maxDecodeDepth bounds nesting so a malformed buffer cannot exhaust the Go
// stack. It matches the prelude's encoder limit.
const maxDecodeDepth = 32

var errMalformedValue = errors.New("malformed sandbox value")

// Encode converts a Go value into the sandbox encoding. Supported values are
// nil, bool, signed and unsigned integers, float32/64, string, []byte,
// []string, []any, and map[string]any (and map[string]string). Map keys are
// written in sorted order so the encoding is deterministic.
func Encode(v any) ([]byte, error) {
	return appendValue(nil, v, 0)
}

// EncodeError encodes a host-side failure that the prelude raises as a Lua
// error at the tenant's call site.
func EncodeError(message string) []byte {
	out := []byte{tagError}
	return appendString(out, message)
}

func appendString(out []byte, s string) []byte {
	out = binary.LittleEndian.AppendUint32(out, uint32(len(s))) // #nosec G115 -- sandbox values are bounded far below 4 GiB
	return append(out, s...)
}

func appendValue(out []byte, v any, depth int) ([]byte, error) {
	if depth > maxDecodeDepth {
		return nil, fmt.Errorf("encode sandbox value: nested deeper than %d", maxDecodeDepth)
	}
	if encoded, ok := appendScalar(out, v); ok {
		return encoded, nil
	}
	switch value := v.(type) {
	case []string:
		out = binary.LittleEndian.AppendUint32(append(out, tagArray), uint32(len(value))) // #nosec G115 -- bounded length
		for _, item := range value {
			out = appendString(append(out, tagString), item)
		}
		return out, nil
	case []any:
		out = binary.LittleEndian.AppendUint32(append(out, tagArray), uint32(len(value))) // #nosec G115 -- bounded length
		var err error
		for _, item := range value {
			if out, err = appendValue(out, item, depth+1); err != nil {
				return nil, err
			}
		}
		return out, nil
	case map[string]string:
		converted := make(map[string]any, len(value))
		for key, item := range value {
			converted[key] = item
		}
		return appendMap(out, converted, depth)
	case map[string]any:
		return appendMap(out, value, depth)
	default:
		return nil, fmt.Errorf("encode sandbox value: unsupported type %T", v)
	}
}

// appendScalar encodes v if it is a nil, boolean, number, or string, and reports whether it was.
func appendScalar(out []byte, v any) ([]byte, bool) {
	switch value := v.(type) {
	case nil:
		return append(out, tagNil), true
	case bool:
		if value {
			return append(out, tagTrue), true
		}
		return append(out, tagFalse), true
	case int:
		return appendInt(out, int64(value)), true
	case int32:
		return appendInt(out, int64(value)), true
	case int64:
		return appendInt(out, value), true
	case uint32:
		return appendInt(out, int64(value)), true
	case uint64:
		if value > math.MaxInt64 {
			return appendFloat(out, float64(value)), true
		}
		return appendInt(out, int64(value)), true
	case float32:
		return appendFloat(out, float64(value)), true
	case float64:
		return appendFloat(out, value), true
	case string:
		return appendString(append(out, tagString), value), true
	case []byte:
		return appendString(append(out, tagString), string(value)), true
	}
	return out, false
}

// appendMap encodes a map with its keys in sorted order, so equal maps encode alike.
func appendMap(out []byte, value map[string]any, depth int) ([]byte, error) {
	keys := make([]string, 0, len(value))
	for key := range value {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out = binary.LittleEndian.AppendUint32(append(out, tagMap), uint32(len(keys))) // #nosec G115 -- bounded length
	var err error
	for _, key := range keys {
		out = appendString(append(out, tagString), key)
		if out, err = appendValue(out, value[key], depth+1); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func appendInt(out []byte, v int64) []byte {
	return binary.LittleEndian.AppendUint64(append(out, tagInt), uint64(v)) // #nosec G115 -- two's complement round trip
}

func appendFloat(out []byte, v float64) []byte {
	return binary.LittleEndian.AppendUint64(append(out, tagFloat), math.Float64bits(v))
}

// Decode parses one sandbox-encoded value. Arrays decode to []any, maps to
// map[string]any (non-string keys are rejected), integers to int64, and
// floats to float64. Trailing bytes are an error.
func Decode(data []byte) (any, error) {
	v, rest, err := decodeValue(data, 0)
	if err != nil {
		return nil, err
	}
	if len(rest) != 0 {
		return nil, fmt.Errorf("%w: %d trailing bytes", errMalformedValue, len(rest))
	}
	return v, nil
}

func decodeValue(data []byte, depth int) (any, []byte, error) {
	if depth > maxDecodeDepth {
		return nil, nil, fmt.Errorf("%w: nested deeper than %d", errMalformedValue, maxDecodeDepth)
	}
	if len(data) == 0 {
		return nil, nil, fmt.Errorf("%w: unexpected end", errMalformedValue)
	}
	tag, data := data[0], data[1:]
	switch tag {
	case tagNil:
		return nil, data, nil
	case tagTrue:
		return true, data, nil
	case tagFalse:
		return false, data, nil
	case tagInt:
		if len(data) < 8 {
			return nil, nil, fmt.Errorf("%w: short integer", errMalformedValue)
		}
		return int64(binary.LittleEndian.Uint64(data)), data[8:], nil // #nosec G115 -- two's complement round trip
	case tagFloat:
		if len(data) < 8 {
			return nil, nil, fmt.Errorf("%w: short float", errMalformedValue)
		}
		return math.Float64frombits(binary.LittleEndian.Uint64(data)), data[8:], nil
	case tagString, tagError:
		s, rest, err := decodeString(data)
		if err != nil {
			return nil, nil, err
		}
		if tag == tagError {
			return nil, nil, fmt.Errorf("%w: unexpected error value %q", errMalformedValue, s)
		}
		return s, rest, nil
	case tagArray:
		return decodeArray(data, depth)
	case tagMap:
		return decodeMap(data, depth)
	default:
		return nil, nil, fmt.Errorf("%w: unknown tag %q", errMalformedValue, tag)
	}
}

func decodeArray(data []byte, depth int) (any, []byte, error) {
	n, rest, err := decodeCount(data)
	if err != nil {
		return nil, nil, err
	}
	items := make([]any, 0, min(n, len(rest)))
	for range n {
		var item any
		if item, rest, err = decodeValue(rest, depth+1); err != nil {
			return nil, nil, err
		}
		items = append(items, item)
	}
	return items, rest, nil
}

func decodeMap(data []byte, depth int) (any, []byte, error) {
	n, rest, err := decodeCount(data)
	if err != nil {
		return nil, nil, err
	}
	entries := make(map[string]any, min(n, len(rest)))
	for range n {
		var key, item any
		if key, rest, err = decodeValue(rest, depth+1); err != nil {
			return nil, nil, err
		}
		name, ok := key.(string)
		if !ok {
			return nil, nil, fmt.Errorf("%w: map key is %T", errMalformedValue, key)
		}
		if item, rest, err = decodeValue(rest, depth+1); err != nil {
			return nil, nil, err
		}
		entries[name] = item
	}
	return entries, rest, nil
}

func decodeCount(data []byte) (int, []byte, error) {
	if len(data) < 4 {
		return 0, nil, fmt.Errorf("%w: short count", errMalformedValue)
	}
	return int(binary.LittleEndian.Uint32(data)), data[4:], nil
}

func decodeString(data []byte) (string, []byte, error) {
	n, rest, err := decodeCount(data)
	if err != nil {
		return "", nil, err
	}
	if n > len(rest) {
		return "", nil, fmt.Errorf("%w: string length %d exceeds buffer", errMalformedValue, n)
	}
	return string(rest[:n]), rest[n:], nil
}
